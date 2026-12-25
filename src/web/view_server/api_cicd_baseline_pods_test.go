package view_server

import (
	"bigdevops/src/models"
	"fmt"
	"strings"
	"testing"

	v1 "k8s.io/api/core/v1"
)

func TestBaselinePods(t *testing.T) {
	r, call := setupAccessTest(t)
	r.GET("/logs", wsBaselineRealtimeLogs)
	dev := addRole(t, "dev")
	user, root := roleUser(t, "dan", dev), roleUser(t, "root", addRole(t, "super"))
	models.Db.Create(&models.JenkinsJobPermission{RoleID: dev.ID, ProjectName: "tt", DeployEnv: "dev", AllowBuild: 2})
	for _, j := range []models.JenkinsJob{{Name: "va", ProjectName: "tt", DeployEnv: "dev"}, {Name: "va-front", ProjectName: "tt", DeployEnv: "dev"},
		{Name: "gone", ProjectName: "tt", DeployEnv: "dev"}, {Name: "core", ProjectName: "bank", DeployEnv: "dev"}} {
		j.InstanceID = 1
		if err := models.Db.Create(&j).Error; err != nil {
			t.Fatal(err)
		}
	}
	pod := func(ns, workload, app string) v1.Pod {
		p := testPod(workload+"-7d9c5b6f4-abcde", "ReplicaSet", workload+"-7d9c5b6f4", "7d9c5b6f4", app, v1.PodRunning)
		p.Namespace = ns
		return p
	}
	pods := []v1.Pod{pod("tt", "va", ""), pod("tt", "va-front", ""), pod("default", "mysql", ""), pod("default", "nova", ""), pod("old", "va", ""),
		pod("default", "gone-v2", ""), pod("default", "xgone", ""), pod("default", "core", "")}
	for _, x := range []struct {
		user          *models.SystemUser
		job, ns, want string
	}{
		{user, "va", "old", "true [old/va]"},                 // 指定的命名空间里有，就只返回那里的
		{user, "va", "default", "true [tt/va old/va]"},       // 只有名称相近的 nova 时，去其他命名空间找
		{user, "gone", "default", "false [default/gone-v2]"}, // 名称相近但不属于这个服务的 xgone 不返回
		{root, "gone", "default", "false [default/gone-v2 default/xgone]"},
	} {
		items, exact := selectBaselinePods(x.user, "super", x.job, "tt", x.ns, pods)
		var names []string
		for _, i := range items {
			names = append(names, i.Namespace+"/"+strings.TrimSuffix(i.Name, "-7d9c5b6f4-abcde"))
		}
		if got := fmt.Sprint(exact, " ", names); got != x.want {
			t.Errorf("%s %s 得到 %s，应为 %s", x.job, x.ns, got, x.want)
		}
	}
	// 没有服务权限时不能查，有权限时不会被拒绝
	if code, b := call("dan", "GET", "/logs?view=pods&instanceId=1&jobName=core&folder=bank&clusterName=dev", ""); code != 403 {
		t.Errorf("越权: %d %s", code, b)
	}
	if code, b := call("dan", "GET", "/logs?view=pods&instanceId=1&jobName=va&folder=tt", ""); code == 403 || !strings.Contains(b, "缺少集群") {
		t.Errorf("%d %s", code, b)
	}
}
