package view_server

import (
	"testing"

	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func testPod(name, kind, owner, hash, app string, phase v1.PodPhase) v1.Pod {
	p := v1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{}}, Status: v1.PodStatus{Phase: phase}}
	if owner != "" {
		yes := true
		p.OwnerReferences = []metav1.OwnerReference{{Kind: kind, Name: owner, Controller: &yes}}
	}
	if hash != "" {
		p.Labels["pod-template-hash"] = hash
	}
	if app != "" {
		p.Labels["app"] = app
	}
	return p
}

func TestFindServicePods(t *testing.T) {
	pods := []v1.Pod{
		testPod("ttcloud-admin-front-7d9c5b6f4-abcde", "ReplicaSet", "ttcloud-admin-front-7d9c5b6f4", "7d9c5b6f4", "ttcloud-admin", v1.PodRunning),
		testPod("ttcloud-admin-6c8d7f9b5-fghjk", "ReplicaSet", "ttcloud-admin-6c8d7f9b5", "6c8d7f9b5", "", v1.PodPending),
		testPod("ttcloud-admin-6c8d7f9b5-lmnpq", "ReplicaSet", "ttcloud-admin-6c8d7f9b5", "6c8d7f9b5", "", v1.PodRunning),
		testPod("mysql-0", "StatefulSet", "mysql", "", "", v1.PodRunning),
		testPod("agent-x2x4z", "DaemonSet", "agent", "", "", v1.PodRunning),
		testPod("order-v2-5f5f5f5f5-bcdfg", "ReplicaSet", "order-v2-5f5f5f5f5", "5f5f5f5f5", "order", v1.PodRunning),
		testPod("solo", "", "", "", "", v1.PodRunning),
	}
	for _, tt := range []struct {
		service, first string
		count          int
		exact          bool
	}{
		{"ttcloud-admin", "ttcloud-admin-6c8d7f9b5-lmnpq", 2, true},
		{"ttcloud-admin-front", "ttcloud-admin-front-7d9c5b6f4-abcde", 1, true},
		{"mysql", "mysql-0", 1, true},
		{"agent", "agent-x2x4z", 1, true},
		{"order", "order-v2-5f5f5f5f5-bcdfg", 1, true},
		{"solo", "solo", 1, true},
		{"ttcloud", "ttcloud-admin-front-7d9c5b6f4-abcde", 3, false},
		{"none", "", 0, false},
	} {
		found, exact := findServicePods(pods, tt.service)
		name := ""
		if p := preferRunningPod(found); p != nil {
			name = p.Name
		}
		if len(found) != tt.count || exact != tt.exact || name != tt.first {
			t.Errorf("%s: 得到 %d 个 exact=%v 首选 %s", tt.service, len(found), exact, name)
		}
	}
}
