package main

import "testing"

func TestPodRoom(t *testing.T) {
	nodes := []byte(`{"items":[
	 {"metadata":{"name":"cp"},"spec":{"taints":[{"effect":"NoSchedule"}]},"status":{"allocatable":{"pods":"110"}}},
	 {"metadata":{"name":"w1"},"spec":{},"status":{"allocatable":{"pods":"110"}}},
	 {"metadata":{"name":"w2"},"spec":{},"status":{"allocatable":{"pods":"110"}}}]}`)
	pods := []byte(`{"items":[
	 {"metadata":{"namespace":"a"},"spec":{"nodeName":"w1"},"status":{"phase":"Running"}},
	 {"metadata":{"namespace":"a"},"spec":{"nodeName":"w1"},"status":{"phase":"Succeeded"}},
	 {"metadata":{"namespace":"e-x1"},"spec":{"nodeName":"w2"},"status":{"phase":"Running"}},
	 {"metadata":{"namespace":"kube-system"},"spec":{"nodeName":"cp"},"status":{"phase":"Running"}}]}`)
	room, err := podRoom(nodes, pods, map[string]bool{"e-x1": true})
	if err != nil || room != 219 {
		t.Fatalf("room = %d, %v; want 219 (control plane tainted, finished pods and lane pods not counted)", room, err)
	}
}
