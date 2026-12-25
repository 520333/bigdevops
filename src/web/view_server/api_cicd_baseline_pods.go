package view_server

import (
	"bigdevops/src/common"
	"bigdevops/src/config"
	"bigdevops/src/models"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// baselinePod 只返回选择日志需要的内容，不带 IP、节点等信息
type baselinePod struct {
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
	Status    string `json:"status"`
}

// getBaselinePods 实时日志里可以选择的 Pod。和实时日志共用接口地址（view=pods），
// 能看日志的角色就能用，不需要开放整个集群的 Pod 列表接口
func getBaselinePods(c *gin.Context) {
	sc := c.MustGet(common.GIN_CTX_CONFIG_CONFIG).(*config.ServerConfig)
	user, err := models.GetUserByUsername(c.GetString(common.GIN_CTX_JWT_USER_NAME))
	if err != nil {
		common.ReqBadFailWithMessage("用户校验失败", c)
		return
	}
	jobName, folder := c.Query("jobName"), c.Query("folder")
	instanceID, _ := strconv.Atoi(c.Query("instanceId"))
	if reason := checkBaselineLogAccess(user, sc.SuperRoleName, uint(instanceID), jobName, folder, "k8s", ""); reason != "" {
		common.Req403WithMessage(reason, c)
		return
	}
	clusterName := strings.TrimSpace(c.Query("clusterName"))
	if _, service, _ := parseFolderAndJobName(folder, jobName); clusterName == "" || service == "" {
		common.ReqBadFailWithMessage("缺少集群或服务名称", c)
		return
	}

	if reason := checkClusterLogAccess(c, user, sc.SuperRoleName, uint(instanceID), clusterName); reason != "" {
		common.Req403WithMessage(reason, c)
		return
	}

	kSet, _, dbCluster, err := getClusterClientsetHelper(c, clusterName)
	if err != nil {
		common.FailWithMessage("连接集群 "+clusterName+" 失败: "+err.Error(), c)
		return
	}
	ctx, cancel := common.GenTimeoutContext(dbCluster.ActionTimeoutSeconds)
	defer cancel()
	list, err := kSet.CoreV1().Pods("").List(ctx, metav1.ListOptions{})
	if err != nil {
		sc.Logger.Error("查询服务的 Pod 失败", zap.String("clusterName", clusterName), zap.String("jobName", jobName), zap.Error(err))
		common.FailWithMessage("查询服务的 Pod 失败，请稍后重试", c)
		return
	}
	items, exact := selectBaselinePods(user, sc.SuperRoleName, jobName, folder, strings.TrimSpace(c.Query("namespace")), list.Items)
	common.OkWithData(gin.H{"items": items, "exact": exact}, c)
}

// selectBaselinePods 优先在指定命名空间里找，没有时再找其他命名空间。只返回用户能打开日志的 Pod
func selectBaselinePods(user *models.SystemUser, superRole, jobName, folder, namespace string, pods []v1.Pod) ([]baselinePod, bool) {
	_, service, _ := parseFolderAndJobName(folder, jobName)
	var inNamespace []v1.Pod
	for _, p := range pods {
		if p.Namespace == namespace {
			inNamespace = append(inNamespace, p)
		}
	}
	found, exact := findServicePods(inNamespace, service)
	if !exact {
		if all, allExact := findServicePods(pods, service); allExact || len(found) == 0 {
			found, exact = all, allExact
		}
	}
	items := []baselinePod{}
	for _, p := range found {
		if checkServicePodAccess(user, superRole, jobName, folder, p) == "" {
			items = append(items, baselinePod{Name: p.Name, Namespace: p.Namespace, Status: podConvert(p).Status})
		}
	}
	return items, exact
}
