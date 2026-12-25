package view_server

import (
	"strings"

	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// podWorkloadName 返回 Pod 所属的 Deployment、StatefulSet 或 DaemonSet 名称，单独创建的 Pod 返回它自己的名称
func podWorkloadName(p *v1.Pod) string {
	owner := metav1.GetControllerOf(p)
	if owner == nil {
		return p.Name
	}
	if owner.Kind == "ReplicaSet" {
		// Deployment 创建的 ReplicaSet 名称是 "Deployment 名称-哈希"
		if hash := p.Labels["pod-template-hash"]; hash != "" {
			return strings.TrimSuffix(owner.Name, "-"+hash)
		}
	}
	return owner.Name
}

// findServicePods 找出服务的 Pod：先按工作负载名称，再按 app 标签，都要求完全一致，
// 避免 ttcloud-admin 匹配到 ttcloud-admin-front。
// 都没有时 exact 为 false，返回名称相近的 Pod，只能让用户自己选
func findServicePods(pods []v1.Pod, service string) (found []*v1.Pod, exact bool) {
	pick := func(match func(p *v1.Pod) bool) []*v1.Pod {
		var res []*v1.Pod
		for i := range pods {
			if match(&pods[i]) {
				res = append(res, &pods[i])
			}
		}
		return res
	}
	if found = pick(func(p *v1.Pod) bool { return podWorkloadName(p) == service }); len(found) > 0 {
		return found, true
	}
	if found = pick(func(p *v1.Pod) bool {
		return p.Labels["app"] == service || p.Labels["app.kubernetes.io/name"] == service
	}); len(found) > 0 {
		return found, true
	}
	return pick(func(p *v1.Pod) bool { return strings.Contains(p.Name, service) }), false
}

// preferRunningPod 优先选正在运行的 Pod
func preferRunningPod(pods []*v1.Pod) *v1.Pod {
	for _, p := range pods {
		if p.Status.Phase == v1.PodRunning && p.DeletionTimestamp == nil {
			return p
		}
	}
	if len(pods) > 0 {
		return pods[0]
	}
	return nil
}
