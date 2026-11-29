from __future__ import annotations

import json
import os
import ssl
import tempfile
import urllib.error
import urllib.request
from dataclasses import dataclass
from ipaddress import IPv4Address
from pathlib import Path

SERVICE_ACCOUNT_ROOT = Path("/var/run/secrets/kubernetes.io/serviceaccount")


@dataclass(frozen=True)
class KubernetesEndpoint:
    """Where SDO's own worker tooling sends a Kubernetes call, and with which credential."""

    base_url: str
    headers: dict[str, str]
    context: ssl.SSLContext | None


def kubernetes_endpoint(root: Path, base_url: str) -> KubernetesEndpoint:
    """The Pod's service account when the container holds its token, else SDO's API proxy.

    A sealed agent Job (``response.findings: hidden``) gives the token to the proxy sidecar alone; the proxy
    lets the worker create and read its own result and read Pods, and supplies the credential itself.
    """

    token = root / "token"
    if token.is_file():
        return KubernetesEndpoint(
            base_url,
            {"Authorization": f"Bearer {token.read_text(encoding='utf-8').strip()}"},
            ssl.create_default_context(cafile=str(root / "ca.crt")),
        )
    proxy = os.environ.get("SDO_API_PROXY_URL", "")
    if proxy:
        return KubernetesEndpoint(proxy, {}, None)
    raise RuntimeError("this worker has no service-account token and no SDO API proxy (SDO_API_PROXY_URL)")


class KubernetesResultPublisher:
    def __init__(self, *, namespace: str, api_host: str | None = None, api_port: str | None = None) -> None:
        self.namespace = namespace
        host = api_host or os.environ.get("KUBERNETES_SERVICE_HOST", "kubernetes.default.svc")
        port = api_port or os.environ.get("KUBERNETES_SERVICE_PORT_HTTPS", "443")
        self.base_url = f"https://{host}:{port}"

    def publish_payload(self, name: str, key: str, payload: str) -> None:
        endpoint = kubernetes_endpoint(SERVICE_ACCOUNT_ROOT, self.base_url)
        body = json.dumps(
            {
                "apiVersion": "v1",
                "kind": "ConfigMap",
                "metadata": {
                    "name": name,
                    "namespace": self.namespace,
                    "annotations": {"sdo.dev/request-sha256": os.environ.get("SDO_REQUEST_SHA256", "")},
                },
                "data": {key: payload},
            }
        ).encode()
        request = urllib.request.Request(
            f"{endpoint.base_url}/api/v1/namespaces/{self.namespace}/configmaps",
            data=body,
            headers={**endpoint.headers, "Content-Type": "application/json"},
            method="POST",
        )
        context = endpoint.context
        try:
            with urllib.request.urlopen(request, context=context, timeout=30):
                return
        except urllib.error.HTTPError as exc:
            if exc.code != 409:
                raise
        # Idempotent Job replay may encounter the result created by its prior
        # incarnation. A matching existing result is already success.
        get_request = urllib.request.Request(
            f"{endpoint.base_url}/api/v1/namespaces/{self.namespace}/configmaps/{name}",
            headers=endpoint.headers,
        )
        with urllib.request.urlopen(get_request, context=context, timeout=30) as response:
            existing = json.loads(response.read())
        if existing.get("data", {}).get(key) != payload:
            raise RuntimeError(f"existing result ConfigMap {name!r} has different payload")


def write_application_kubeconfig(namespace: str) -> Path | None:
    """Point in-pod kubectl at the recording proxy, defaulting to ``namespace``.

    A responder Job may run in the controller's own namespace, so the pod's
    service-account namespace is not the application. With ``SDO_API_PROXY_URL``
    set, every Kubernetes call goes through SDO's recording proxy, which holds
    the credential; the kubeconfig carries none. Without a proxy, in a pod, the
    pod's service account is used directly; outside a pod (no token) the
    ambient kubeconfig is left untouched.
    """

    proxy_url = os.environ.get("SDO_API_PROXY_URL", "")
    if proxy_url:
        proxy_address = os.environ.get("SDO_API_PROXY_ADDRESS") or "127.0.0.1:18080"
        host, _, port = proxy_address.rpartition(":")
        if port != "18080" or not IPv4Address(host).is_loopback:
            raise ValueError("SDO_API_PROXY_ADDRESS must be an IPv4 loopback address on port 18080")
        if proxy_url != f"http://{proxy_address}":
            raise ValueError("SDO_API_PROXY_URL must be the responder localhost proxy")
        cluster: dict[str, str] = {"server": proxy_url}
        user: dict[str, str] = {}
    else:
        token = SERVICE_ACCOUNT_ROOT / "token"
        host = os.environ.get("KUBERNETES_SERVICE_HOST", "").strip()
        if not token.is_file() or not host:
            return None
        port = os.environ.get("KUBERNETES_SERVICE_PORT_HTTPS", "443")
        cluster = {"server": f"https://{host}:{port}", "certificate-authority": str(SERVICE_ACCOUNT_ROOT / "ca.crt")}
        user = {"tokenFile": str(token)}
    config = {
        "apiVersion": "v1",
        "kind": "Config",
        "clusters": [{"name": "in-cluster", "cluster": cluster}],
        "users": [{"name": "responder", "user": user}],
        "contexts": [
            {"name": "application", "context": {"cluster": "in-cluster", "user": "responder", "namespace": namespace}}
        ],
        "current-context": "application",
    }
    path = Path(tempfile.gettempdir()) / "sdo-responder-kubeconfig.json"
    path.write_text(json.dumps(config), encoding="utf-8")
    path.chmod(0o600)
    return path


def export_proxy_kubeconfig(namespace: str) -> None:
    """Make kubectl and every kubeconfig client in this agent Job use the recording proxy, when it exists."""

    if not os.environ.get("SDO_API_PROXY_URL"):
        return
    kubeconfig = write_application_kubeconfig(namespace)
    if kubeconfig is not None:
        os.environ["KUBECONFIG"] = str(kubeconfig)
