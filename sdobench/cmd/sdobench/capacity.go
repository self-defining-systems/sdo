package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/env"
	"github.com/self-defining-systems/sdo/sdobench/internal/run"
)

// podRoom returns how many more pods the cluster's schedulable nodes take:
// allocatable pods minus the pods placed on them (finished pods do not count;
// nor do pods in the namespaces in skip, which a lane will replace).
func podRoom(nodesJSON, podsJSON []byte, skip map[string]bool) (int, error) {
	var nodes struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Spec struct {
				Unschedulable bool `json:"unschedulable"`
				Taints        []struct {
					Effect string `json:"effect"`
				} `json:"taints"`
			} `json:"spec"`
			Status struct {
				Allocatable map[string]string `json:"allocatable"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal(nodesJSON, &nodes); err != nil {
		return 0, fmt.Errorf("parse nodes: %w", err)
	}
	var pods struct {
		Items []struct {
			Metadata struct {
				Namespace string `json:"namespace"`
			} `json:"metadata"`
			Spec struct {
				NodeName string `json:"nodeName"`
			} `json:"spec"`
			Status struct {
				Phase string `json:"phase"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal(podsJSON, &pods); err != nil {
		return 0, fmt.Errorf("parse pods: %w", err)
	}
	used := map[string]int{}
	for _, p := range pods.Items {
		if p.Status.Phase == "Succeeded" || p.Status.Phase == "Failed" || skip[p.Metadata.Namespace] {
			continue
		}
		used[p.Spec.NodeName]++
	}
	room := 0
	for _, n := range nodes.Items {
		noSchedule := n.Spec.Unschedulable
		for _, t := range n.Spec.Taints {
			noSchedule = noSchedule || t.Effect == "NoSchedule"
		}
		if noSchedule {
			continue
		}
		var alloc int
		fmt.Sscanf(n.Status.Allocatable["pods"], "%d", &alloc)
		room += max(0, alloc-used[n.Metadata.Name])
	}
	return room, nil
}

// clusterRoom reads a cluster's free pod room on this host, not counting the
// pods of the namespaces in skip (lanes that will be replaced).
func clusterRoom(ctx context.Context, kubeContext string, skip []string) (int, error) {
	e := env.Env{KubeContext: kubeContext, Namespace: "default"}
	nodes, err := e.Kubectl(ctx, "get", "nodes", "-o", "json")
	if err != nil {
		return 0, err
	}
	pods, err := e.Kubectl(ctx, "get", "pods", "-A", "-o", "json")
	if err != nil {
		return 0, err
	}
	sk := map[string]bool{}
	for _, n := range skip {
		sk[n] = true
	}
	return podRoom(nodes, pods, sk)
}

// runPodRoom implements `sdobench pod-room --cluster C [--skip ns,...]`: it
// prints the cluster's free pod room (a suite asks a remote host this way).
func runPodRoom(args []string) int {
	fs := flag.NewFlagSet("pod-room", flag.ContinueOnError)
	cluster := fs.String("cluster", defaultCluster(), "kind cluster (default $SDOBENCH_KIND_CLUSTER, else sdobench)")
	skip := fs.String("skip", "", "namespaces whose pods do not count (comma-separated)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	room, err := clusterRoom(ctx, "kind-"+*cluster, splitList(*skip))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Println(room)
	return 0
}

// roomFunc reads the free pod room of a lane's cluster, not counting the
// namespaces in skip.
type roomFunc func(ctx context.Context, l run.Lane, skip []string) (int, error)

// fitLanes drops lanes from clusters (local, or on a remote host) without room
// for lanePods pods per lane, and says so.
func fitLanes(ctx context.Context, lanes []run.Lane, lanePods int, room roomFunc) ([]run.Lane, error) {
	if lanePods <= 0 {
		return lanes, nil
	}
	byCluster := map[string][]run.Lane{}
	var order []string
	var out []run.Lane
	for _, l := range lanes {
		c := l.Cluster()
		if byCluster[c] == nil {
			order = append(order, c)
		}
		byCluster[c] = append(byCluster[c], l)
	}
	for _, c := range order {
		ls := byCluster[c]
		var skip []string
		for _, l := range ls {
			skip = append(skip, l.Env.Namespace)
		}
		free, err := room(ctx, ls[0], skip)
		if err != nil {
			return nil, fmt.Errorf("pod room of %s: %w", c, err)
		}
		fit := min(len(ls), free/lanePods)
		if fit < len(ls) {
			var names []string
			for _, l := range ls[fit:] {
				names = append(names, l.Env.Namespace)
			}
			fmt.Fprintf(os.Stderr, "suite: cluster %s has room for %d more pods: %d lanes of %d pods fit, dropping %s (raise maxPods, add nodes, or set --lane-pods)\n",
				c, free, fit, lanePods, strings.Join(names, " "))
		}
		out = append(out, ls[:fit]...)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no lane fits: no cluster has room for %d pods", lanePods)
	}
	return out, nil
}
