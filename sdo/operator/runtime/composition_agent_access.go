package runtime

import (
	"fmt"

	"sdo.dev/operator/worker_registry"
)

// The agent-access parts of the composition root: how far agent Jobs reach SDO's own stores. With findings shown
// they reach what they always did. With findings hidden every store SDO keeps a finding in is out of the agent's
// reach, not only out of its task and tools: the control namespace is sealed at the agent's API proxy and the token
// that could go around it stays with the proxy (worker_registry.ControlSeal), the incident's controller captures
// are masked, past outcomes and corpus cases leave the checkout (ResponderView.CheckoutExclusions), and the
// environment no longer names the controller's state ConfigMap.

// AgentSeal is the seal every responder-side agent Job (responder, investigator, closing turn) runs under, given
// SDO's control namespace and the application's. Findings shown: none. Findings hidden: the control namespace is
// sealed, so it must be a namespace of its own: sealing one the application shares would seal the application.
func (c Composition) AgentSeal(control, application string) (worker_registry.ControlSeal, error) {
	if c.Selected.FindingsVisible {
		return worker_registry.ControlSeal{}, nil
	}
	if control == "" || control == application {
		return worker_registry.ControlSeal{}, fmt.Errorf("response.findings hidden needs a control namespace apart from the application namespace %q (install with a control namespace): the agent's API proxy seals the control namespace, where SDO keeps its findings", application)
	}
	return worker_registry.ControlSeal{Namespace: control}, nil
}

// AgentStateEnvironment is the responder environment that locates the controller's state ConfigMap (namespace/name):
// none when findings are hidden, since that ConfigMap carries them.
func (c Composition) AgentStateEnvironment(control string) map[string]string {
	if !c.Selected.FindingsVisible {
		return nil
	}
	return map[string]string{ControllerStateEnvironment: controllerStateLocation(control)}
}
