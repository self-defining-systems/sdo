package operatorcli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"os"

	contracts "sdo.dev/operator/contracts/gen/sdodev/contracts/v1alpha1"
	"sdo.dev/operator/worker_registry"
)

// RunStandby keeps the configured command in the registry. The production
// daemon knows only protobuf tasks, the filesystem transport and process IO.
func RunStandby(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("standby", flag.ContinueOnError)
	raw := flags.String("command-json", "", "registered command")
	if err := flags.Parse(args); err != nil {
		return err
	}
	var command []string
	if err := json.Unmarshal([]byte(*raw), &command); err != nil {
		return err
	}
	address, err := apiProxyAddress()
	if err != nil {
		return err
	}
	return worker_registry.RunStandbyDaemon(ctx, worker_registry.StandbyDaemonOptions{Inbox: "/sdo/request", Ready: "/sdo/standby/ready/agent", Checkout: "/sdo/proposal", SessionDirectory: "/sdo/session", Command: command, ProxyAddress: address})
}

func RunStandbyHistory(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("standby-history", flag.ContinueOnError)
	directory := flags.String("directory", "", "private history directory")
	recording := flags.Bool("recording", false, "record the agent's Kubernetes calls")
	sealNamespace := flags.String("seal-namespace", "", "seal SDO's control namespace at the proxy (api-proxy --seal-namespace)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *directory == "" {
		return errors.New("standby history requires directory")
	}
	task, err := worker_registry.AwaitStandbyTask(ctx, "/sdo/request", "/sdo/standby/ready/history")
	if err != nil {
		return err
	}
	request := new(contracts.IncidentRequest)
	if err := task.GetRequest().UnmarshalTo(request); err != nil {
		return err
	}
	proxyArgs := []string{"--scope", "incident:" + request.GetIncidentId(), "--directory", *directory}
	if *recording {
		proxyArgs = append(proxyArgs, "--recording")
	}
	if *sealNamespace != "" {
		// The binding writes the task's environment before the task, so its result ConfigMap is known by now.
		result, err := worker_registry.StandbyResultConfigMap("/sdo/request")
		if err != nil {
			return err
		}
		proxyArgs = append(proxyArgs, "--seal-namespace", *sealNamespace, "--seal-result", result)
	}
	return RunAPIProxy(ctx, proxyArgs)
}

func RunStandbyReady(args []string) error {
	if len(args) != 1 {
		return errors.New("standby-ready requires readiness path")
	}
	_, err := os.Stat(args[0])
	return err
}
