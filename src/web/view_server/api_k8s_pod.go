package view_server

import (
	"bigdevops/src/cache"
	"bigdevops/src/common"
	"bigdevops/src/config"
	"bigdevops/src/models"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"go.uber.org/zap"
	yaml3 "gopkg.in/yaml.v3"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/remotecommand"
	utilexec "k8s.io/client-go/util/exec"
)

type OnePod struct {
	Name           string   `json:"name"`
	Namespace      string   `json:"namespace"`
	Status         string   `json:"status"`
	Ready          string   `json:"ready"`          // "1/1"
	ReadyContainer int      `json:"readyContainer"` // 1
	TotalContainer int      `json:"totalContainer"` // 1
	PodIP          string   `json:"podIP"`
	HostIP         string   `json:"hostIP"`
	NodeName       string   `json:"nodeName"`
	Restarts       int32    `json:"restarts"`
	LastRestartAgo string   `json:"lastRestartAgo"` // "(48d ago)"
	Age            string   `json:"age"`            // "211 天"
	Containers     []string `json:"containers"`     // 原生 K8s 容器名称 (c.Name)
	Images         []string `json:"images"`
	CreatedAt      string   `json:"createdAt"`
}

type K8sCreatePodReq struct {
	ClusterName string `json:"clusterName"`
	Namespace   string `json:"namespace"`
	YamlContent string `json:"yamlContent"`
}

type K8sDeletePodReq struct {
	ClusterName string `json:"clusterName"`
	Namespace   string `json:"namespace"`
	Name        string `json:"name"`
}

type K8sPodItem struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

type K8sDeletePodBatchReq struct {
	ClusterName string       `json:"clusterName"`
	Namespace   string       `json:"namespace"`
	Names       []string     `json:"names"`
	Items       []K8sPodItem `json:"items"`
}

func podConvert(p *v1.Pod) *OnePod {
	if p == nil {
		return nil
	}
	status := string(p.Status.Phase)
	if p.DeletionTimestamp != nil {
		status = "Terminating"
	} else {
		for _, cs := range p.Status.ContainerStatuses {
			if cs.State.Waiting != nil && cs.State.Waiting.Reason != "" {
				status = cs.State.Waiting.Reason
				break
			}
		}
	}

	totalContainers := len(p.Spec.Containers)
	readyContainers := 0
	for _, cs := range p.Status.ContainerStatuses {
		if cs.Ready {
			readyContainers++
		}
	}
	readyStr := fmt.Sprintf("%d/%d", readyContainers, totalContainers)

	var restarts int32
	var latestFinishedAt time.Time
	for _, cs := range p.Status.ContainerStatuses {
		restarts += cs.RestartCount
		if cs.LastTerminationState.Terminated != nil && !cs.LastTerminationState.Terminated.FinishedAt.IsZero() {
			if cs.LastTerminationState.Terminated.FinishedAt.Time.After(latestFinishedAt) {
				latestFinishedAt = cs.LastTerminationState.Terminated.FinishedAt.Time
			}
		}
	}

	lastRestartAgo := ""
	if restarts > 0 && !latestFinishedAt.IsZero() {
		dur := time.Since(latestFinishedAt)
		if days := int(dur.Hours() / 24); days > 0 {
			lastRestartAgo = fmt.Sprintf("(%dd ago)", days)
		} else if hours := int(dur.Hours()); hours > 0 {
			lastRestartAgo = fmt.Sprintf("(%dh ago)", hours)
		} else if mins := int(dur.Minutes()); mins > 0 {
			lastRestartAgo = fmt.Sprintf("(%dm ago)", mins)
		} else {
			lastRestartAgo = fmt.Sprintf("(%ds ago)", int(dur.Seconds()))
		}
	}

	ageStr := "-"
	if !p.CreationTimestamp.IsZero() {
		dur := time.Since(p.CreationTimestamp.Time)
		if days := int(dur.Hours() / 24); days > 0 {
			ageStr = fmt.Sprintf("%d 天", days)
		} else if hours := int(dur.Hours()); hours > 0 {
			ageStr = fmt.Sprintf("%d 小时", hours)
		} else if mins := int(dur.Minutes()); mins > 0 {
			ageStr = fmt.Sprintf("%d 分钟", mins)
		} else {
			ageStr = fmt.Sprintf("%d 秒", int(dur.Seconds()))
		}
	}

	var containers []string
	var images []string
	for _, c := range p.Spec.Containers {
		containers = append(containers, c.Name)
		images = append(images, c.Image)
	}
	createdAt := ""
	if !p.CreationTimestamp.IsZero() {
		createdAt = p.CreationTimestamp.Format("2006-01-02 15:04:05")
	}

	return &OnePod{
		Name:           p.Name,
		Namespace:      p.Namespace,
		Status:         status,
		Ready:          readyStr,
		ReadyContainer: readyContainers,
		TotalContainer: totalContainers,
		PodIP:          p.Status.PodIP,
		HostIP:         p.Status.HostIP,
		NodeName:       p.Spec.NodeName,
		Restarts:       restarts,
		LastRestartAgo: lastRestartAgo,
		Age:            ageStr,
		Containers:     containers,
		Images:         images,
		CreatedAt:      createdAt,
	}
}

// isK8sConnError 判断底层 K8s 请求是否属于网络连接不可达、超时或连接拒绝等集群连接异常
func isK8sConnError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "context deadline exceeded") ||
		strings.Contains(msg, "Client.Timeout") ||
		strings.Contains(msg, "connection refused") ||
		strings.Contains(msg, "i/o timeout") ||
		strings.Contains(msg, "dial tcp") ||
		strings.Contains(msg, "no route to host") ||
		strings.Contains(msg, "network is unreachable")
}

// getClusterClientsetHelper 获取 K8s ClientSet 辅助函数
func getClusterClientsetHelper(c *gin.Context, clusterName string) (*kubernetes.Clientset, *dynamic.DynamicClient, *models.K8sCluster, error) {
	sc := c.MustGet(common.GIN_CTX_CONFIG_CONFIG).(*config.ServerConfig)
	dbCluster, err := models.GetK8sClusterByName(clusterName)
	if err != nil {
		sc.Logger.Error("根据name找k8s集群错误", zap.String("clusterName", clusterName), zap.Error(err))
		return nil, nil, nil, err
	}

	kc := c.MustGet(common.GIN_CTX_K8S_CACHE).(*cache.K8sClusterCache)
	kSet := kc.GetClusterClientSetById(dbCluster.ID)
	dSet := kc.GetClusterDynamicClientById(dbCluster.ID)

	// 若未在内存缓存中，或最近一次集群探活探测失败（连接不可达/超时/凭据异常），直接返回统一报错，避免网络阻塞与超时
	if kSet == nil || dSet == nil || !kc.GetClusterProbeResultById(dbCluster.ID) {
		sc.Logger.Error("获取k8s集群ClientSet失败或探活异常", zap.Uint("cluster_id", dbCluster.ID), zap.String("clusterName", clusterName))
		return nil, nil, dbCluster, errors.New("获取集群客户端句柄失败，请检查集群连接状态")
	}

	return kSet, dSet, dbCluster, nil
}

// @Summary      获取集群Namespace命名空间列表
// @Description  获取集群Namespace命名空间列表 接口
// @Tags         k8s-pod
// @Accept       json
// @Produce      json
// @Success      200 {object} common.BaseResp "获取集群Namespace命名空间列表 响应结果"
// @Router       /k8s/getK8sNamespaceList [get]
// @Security     Bearer
func getK8sNamespaceList(c *gin.Context) {
	sc := c.MustGet(common.GIN_CTX_CONFIG_CONFIG).(*config.ServerConfig)
	clusterName := c.Query("clusterName")
	if clusterName == "" {
		common.FailWithMessage("clusterName 参数不能为空", c)
		return
	}

	kSet, _, dbCluster, err := getClusterClientsetHelper(c, clusterName)
	if err != nil {
		sc.Logger.Error("获取集群 ClientSet 失败", zap.String("clusterName", clusterName), zap.Error(err))
		common.FailWithMessage(err.Error(), c)
		return
	}

	ctx, cancel := common.GenTimeoutContext(dbCluster.ActionTimeoutSeconds)
	defer cancel()

	nsList, err := kSet.CoreV1().Namespaces().List(ctx, metav1.ListOptions{})
	if err != nil {
		sc.Logger.Error("查询命名空间列表失败", zap.String("clusterName", clusterName), zap.Error(err))
		if isK8sConnError(err) {
			common.FailWithMessage("获取集群客户端句柄失败，请检查集群连接状态", c)
			return
		}
		common.FailWithMessage("查询命名空间列表失败: "+err.Error(), c)
		return
	}

	var res []string
	for _, ns := range nsList.Items {
		res = append(res, ns.Name)
	}

	common.OkWithDetailed(res, "ok", c)
}

// @Summary      获取K8s Pod列表
// @Description  获取K8s Pod列表 接口
// @Tags         k8s-pod
// @Accept       json
// @Produce      json
// @Success      200 {object} common.BaseResp "获取K8s Pod列表 响应结果"
// @Router       /k8s/getK8sPodList [get]
// @Security     Bearer
func getK8sPodList(c *gin.Context) {
	sc := c.MustGet(common.GIN_CTX_CONFIG_CONFIG).(*config.ServerConfig)
	clusterName := c.Query("clusterName")
	namespace := c.Query("namespace")
	keyword := strings.TrimSpace(c.Query("keyword"))

	if clusterName == "" {
		common.FailWithMessage("clusterName 参数不能为空", c)
		return
	}

	kSet, _, dbCluster, err := getClusterClientsetHelper(c, clusterName)
	if err != nil {
		sc.Logger.Error("获取集群 ClientSet 失败", zap.String("clusterName", clusterName), zap.Error(err))
		common.FailWithMessage(err.Error(), c)
		return
	}

	ctx, cancel := common.GenTimeoutContext(dbCluster.ActionTimeoutSeconds)
	defer cancel()

	podList, err := kSet.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		sc.Logger.Error("获取 Pod 列表失败", zap.String("clusterName", clusterName), zap.String("namespace", namespace), zap.Error(err))
		if isK8sConnError(err) {
			common.FailWithMessage("获取集群客户端句柄失败，请检查集群连接状态", c)
			return
		}
		common.FailWithMessage("获取 Pod 列表失败: "+err.Error(), c)
		return
	}

	// 按服务查找，用于服务基线的实时日志
	if service := strings.TrimSpace(c.Query("service")); service != "" {
		found, exact := findServicePods(podList.Items, service)
		items := make([]*OnePod, 0, len(found))
		for _, p := range found {
			items = append(items, podConvert(p))
		}
		common.OkWithDetailed(gin.H{"items": items, "total": len(items), "exact": exact}, "ok", c)
		return
	}

	var items []*OnePod
	for i := range podList.Items {
		p := &podList.Items[i]
		if keyword != "" {
			if !strings.Contains(p.Name, keyword) && !strings.Contains(p.Status.PodIP, keyword) && !strings.Contains(p.Spec.NodeName, keyword) {
				continue
			}
		}

		podObj := podConvert(p)
		if podObj != nil {
			items = append(items, podObj)
		}
	}

	common.OkWithDetailed(gin.H{
		"items": items,
		"total": len(items),
	}, "ok", c)
}

// @Summary      获取指定Pod声明YAML
// @Description  获取指定Pod声明YAML 接口
// @Tags         k8s-pod
// @Accept       json
// @Produce      json
// @Success      200 {object} common.BaseResp "获取指定Pod声明YAML 响应结果"
// @Router       /k8s/getK8sPodYaml [get]
// @Security     Bearer
func getK8sPodYaml(c *gin.Context) {
	sc := c.MustGet(common.GIN_CTX_CONFIG_CONFIG).(*config.ServerConfig)
	clusterName := c.Query("clusterName")
	namespace := c.Query("namespace")
	name := c.Query("name")

	if clusterName == "" || namespace == "" || name == "" {
		common.FailWithMessage("clusterName、namespace 和 name 参数不能为空", c)
		return
	}

	kSet, _, dbCluster, err := getClusterClientsetHelper(c, clusterName)
	if err != nil {
		common.FailWithMessage("获取集群客户端失败: "+err.Error(), c)
		return
	}

	ctx, cancel := common.GenTimeoutContext(dbCluster.ActionTimeoutSeconds)
	defer cancel()

	pod, err := kSet.CoreV1().Pods(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		sc.Logger.Error("获取 Pod 详情失败", zap.String("name", name), zap.Error(err))
		common.FailWithMessage("获取 Pod 详情失败: "+err.Error(), c)
		return
	}

	podBytes, err := json.Marshal(pod)
	if err != nil {
		common.FailWithMessage("序列化 Pod 失败: "+err.Error(), c)
		return
	}

	var mapObj map[string]interface{}
	_ = json.Unmarshal(podBytes, &mapObj)

	// 🚀 Client-Go typed Struct 序列化时不会自动带 apiVersion 和 kind，此处手动补全保证标准 YAML 格式
	if mapObj["apiVersion"] == nil || mapObj["apiVersion"] == "" {
		mapObj["apiVersion"] = "v1"
	}
	if mapObj["kind"] == nil || mapObj["kind"] == "" {
		mapObj["kind"] = "Pod"
	}

	delete(mapObj, "status") // 移除运行时状态冗余字段

	if metadata, ok := mapObj["metadata"].(map[string]interface{}); ok {
		delete(metadata, "managedFields")
		delete(metadata, "resourceVersion")
		delete(metadata, "uid")
		delete(metadata, "generation")
		delete(metadata, "creationTimestamp")
	}

	yamlBytes, err := yaml3.Marshal(mapObj)
	if err != nil {
		common.FailWithMessage("转换为 YAML 失败: "+err.Error(), c)
		return
	}

	common.OkWithDetailed(string(yamlBytes), "ok", c)
}

// @Summary      创建/应用Pod声明
// @Description  创建/应用Pod声明 接口
// @Tags         k8s-pod
// @Accept       json
// @Produce      json
// @Success      200 {object} common.BaseResp "创建/应用Pod声明 响应结果"
// @Router       /k8s/createK8sPod [post]
// @Security     Bearer
func createK8sPod(c *gin.Context) {
	sc := c.MustGet(common.GIN_CTX_CONFIG_CONFIG).(*config.ServerConfig)
	var reqObj K8sCreatePodReq
	if err := c.ShouldBindJSON(&reqObj); err != nil {
		common.FailWithMessage("请求参数格式解析失败: "+err.Error(), c)
		return
	}

	if reqObj.ClusterName == "" || reqObj.YamlContent == "" {
		common.FailWithMessage("集群名称与 YAML 内容不能为空", c)
		return
	}

	kSet, dSet, dbCluster, err := getClusterClientsetHelper(c, reqObj.ClusterName)
	if err != nil {
		common.FailWithMessage("获取集群客户端失败: "+err.Error(), c)
		return
	}

	err = DynamicObjApply(kSet, dSet, dbCluster.ActionTimeoutSeconds, []byte(reqObj.YamlContent))
	if err != nil {
		sc.Logger.Error("创建 Pod 失败", zap.Error(err))
		common.FailWithMessage("创建 Pod 失败: "+err.Error(), c)
		return
	}

	common.OkWithMessage("Pod 创建/应用成功", c)
}

// @Summary      更新Pod配置
// @Description  更新Pod配置 接口
// @Tags         k8s-pod
// @Accept       json
// @Produce      json
// @Success      200 {object} common.BaseResp "更新Pod配置 响应结果"
// @Router       /k8s/updateK8sPod [post]
// @Security     Bearer
func updateK8sPod(c *gin.Context) {
	sc := c.MustGet(common.GIN_CTX_CONFIG_CONFIG).(*config.ServerConfig)
	var reqObj K8sCreatePodReq
	if err := c.ShouldBindJSON(&reqObj); err != nil {
		common.FailWithMessage("请求参数格式解析失败: "+err.Error(), c)
		return
	}

	if reqObj.ClusterName == "" || reqObj.YamlContent == "" {
		common.FailWithMessage("集群名称与 YAML 内容不能为空", c)
		return
	}

	kSet, dSet, dbCluster, err := getClusterClientsetHelper(c, reqObj.ClusterName)
	if err != nil {
		common.FailWithMessage("获取集群客户端失败: "+err.Error(), c)
		return
	}

	err = DynamicObjApply(kSet, dSet, dbCluster.ActionTimeoutSeconds, []byte(reqObj.YamlContent))
	if err != nil {
		sc.Logger.Error("更新 Pod 失败", zap.Error(err))
		common.FailWithMessage("更新 Pod 失败: "+err.Error(), c)
		return
	}

	common.OkWithMessage("Pod 更新成功", c)
}

// @Summary      删除Pod
// @Description  删除Pod 接口
// @Tags         k8s-pod
// @Accept       json
// @Produce      json
// @Success      200 {object} common.BaseResp "删除Pod 响应结果"
// @Router       /k8s/deleteK8sPod [post]
// @Security     Bearer
func deleteK8sPod(c *gin.Context) {
	sc := c.MustGet(common.GIN_CTX_CONFIG_CONFIG).(*config.ServerConfig)
	var reqObj K8sDeletePodReq
	if err := c.ShouldBindJSON(&reqObj); err != nil {
		common.FailWithMessage("请求参数格式解析失败: "+err.Error(), c)
		return
	}

	if reqObj.ClusterName == "" || reqObj.Namespace == "" || reqObj.Name == "" {
		common.FailWithMessage("集群名称、命名空间与 Pod 名称不能为空", c)
		return
	}

	kSet, _, dbCluster, err := getClusterClientsetHelper(c, reqObj.ClusterName)
	if err != nil {
		common.FailWithMessage("获取集群客户端失败: "+err.Error(), c)
		return
	}

	ctx, cancel := common.GenTimeoutContext(dbCluster.ActionTimeoutSeconds)
	defer cancel()

	err = kSet.CoreV1().Pods(reqObj.Namespace).Delete(ctx, reqObj.Name, metav1.DeleteOptions{})
	if err != nil {
		sc.Logger.Error("删除 Pod 失败", zap.String("pod", reqObj.Name), zap.Error(err))
		common.FailWithMessage("删除 Pod 失败: "+err.Error(), c)
		return
	}

	common.OkWithMessage(fmt.Sprintf("Pod [%s] 删除请求已提交", reqObj.Name), c)
}

// @Summary      批量删除Pod
// @Description  批量删除Pod 接口
// @Tags         k8s-pod
// @Accept       json
// @Produce      json
// @Success      200 {object} common.BaseResp "批量删除Pod 响应结果"
// @Router       /k8s/deleteK8sPodBatch [post]
// @Security     Bearer
func deleteK8sPodBatch(c *gin.Context) {
	sc := c.MustGet(common.GIN_CTX_CONFIG_CONFIG).(*config.ServerConfig)
	var reqObj K8sDeletePodBatchReq
	if err := c.ShouldBindJSON(&reqObj); err != nil {
		common.FailWithMessage("请求参数格式解析失败: "+err.Error(), c)
		return
	}

	if reqObj.ClusterName == "" {
		common.FailWithMessage("集群名称不能为空", c)
		return
	}

	var targets []K8sPodItem
	if len(reqObj.Items) > 0 {
		targets = reqObj.Items
	} else if len(reqObj.Names) > 0 {
		for _, name := range reqObj.Names {
			targets = append(targets, K8sPodItem{
				Namespace: reqObj.Namespace,
				Name:      name,
			})
		}
	}

	if len(targets) == 0 {
		common.FailWithMessage("要删除的 Pod 列表不能为空", c)
		return
	}

	kSet, _, dbCluster, err := getClusterClientsetHelper(c, reqObj.ClusterName)
	if err != nil {
		common.FailWithMessage("获取集群客户端失败: "+err.Error(), c)
		return
	}

	ctx, cancel := common.GenTimeoutContext(dbCluster.ActionTimeoutSeconds)
	defer cancel()

	var successNames []string
	var failNames []string

	for _, item := range targets {
		if item.Name == "" {
			continue
		}
		ns := item.Namespace
		if ns == "" {
			ns = reqObj.Namespace
		}
		if ns == "" {
			p, err := kSet.CoreV1().Pods("").Get(ctx, item.Name, metav1.GetOptions{})
			if err == nil && p != nil {
				ns = p.Namespace
			}
		}
		if ns == "" {
			ns = "default"
		}

		err := kSet.CoreV1().Pods(ns).Delete(ctx, item.Name, metav1.DeleteOptions{})
		if err != nil {
			sc.Logger.Error("批量删除中单个 Pod 删除失败", zap.String("name", item.Name), zap.Error(err))
			failNames = append(failNames, item.Name)
		} else {
			successNames = append(successNames, item.Name)
		}
	}

	common.OkWithDetailed(gin.H{
		"successCount": len(successNames),
		"failCount":    len(failNames),
		"successNames": successNames,
		"failNames":    failNames,
	}, "批量删除完成", c)
}

// @Summary      获取Pod容器日志
// @Description  获取Pod容器日志 接口
// @Tags         k8s-pod
// @Accept       json
// @Produce      json
// @Success      200 {object} common.BaseResp "获取Pod容器日志 响应结果"
// @Router       /k8s/getK8sPodLogs [get]
// @Security     Bearer
func getK8sPodLogs(c *gin.Context) {
	sc := c.MustGet(common.GIN_CTX_CONFIG_CONFIG).(*config.ServerConfig)
	clusterName := c.Query("clusterName")
	namespace := c.Query("namespace")
	name := c.Query("name")
	container := c.Query("container")
	tailLinesStr := c.Query("tailLines")

	if clusterName == "" || namespace == "" || name == "" {
		common.FailWithMessage("clusterName、namespace 和 name 不能为空", c)
		return
	}

	kSet, _, dbCluster, err := getClusterClientsetHelper(c, clusterName)
	if err != nil {
		common.FailWithMessage("获取集群客户端失败: "+err.Error(), c)
		return
	}

	tailLines := int64(200)
	if tailLinesStr != "" {
		if t, err := strconv.ParseInt(tailLinesStr, 10, 64); err == nil && t > 0 {
			tailLines = t
		}
	}

	// 如果未指定 container，先获取 Pod 信息的第一个容器
	if container == "" {
		ctx, cancel := common.GenTimeoutContext(dbCluster.ActionTimeoutSeconds)
		p, err := kSet.CoreV1().Pods(namespace).Get(ctx, name, metav1.GetOptions{})
		cancel()
		if err == nil && p != nil && len(p.Spec.Containers) > 0 {
			container = p.Spec.Containers[0].Name
		}
	}

	opts := &v1.PodLogOptions{
		Container: container,
		TailLines: &tailLines,
	}

	ctx, cancel := common.GenTimeoutContext(dbCluster.ActionTimeoutSeconds)
	defer cancel()

	req := kSet.CoreV1().Pods(namespace).GetLogs(name, opts)
	podLogs, err := req.Stream(ctx)
	if err != nil {
		sc.Logger.Error("获取 Pod 日志失败", zap.String("pod", name), zap.Error(err))
		common.FailWithMessage("获取 Pod 日志失败: "+err.Error(), c)
		return
	}
	defer podLogs.Close()

	logBytes, err := io.ReadAll(podLogs)
	if err != nil {
		common.FailWithMessage("读取 Pod 日志数据失败: "+err.Error(), c)
		return
	}

	common.OkWithDetailed(gin.H{
		"log":       string(logBytes),
		"container": container,
	}, "ok", c)
}

var podExecUpgrader = websocket.Upgrader{
	CheckOrigin: func(r *http.Request) bool { return true },
}

type TerminalMessage struct {
	Op   string `json:"op"` // "stdin" | "resize"
	Data string `json:"data"`
	Rows uint16 `json:"rows"`
	Cols uint16 `json:"cols"`
}

type TerminalSession struct {
	ctx      context.Context
	cancel   context.CancelFunc
	wsConn   *websocket.Conn
	out      *wsTextWriter
	sizeChan chan remotecommand.TerminalSize
	pending  []byte // 一次没读完的输入，粘贴大段内容时会用到
}

// newTerminalSession 浏览器断开时会调用 cancel，结束容器里的会话
func newTerminalSession(ctx context.Context, cancel context.CancelFunc, conn *websocket.Conn) *TerminalSession {
	return &TerminalSession{ctx: ctx, cancel: cancel, wsConn: conn, out: &wsTextWriter{conn: conn}, sizeChan: make(chan remotecommand.TerminalSize, 10)}
}

func (t *TerminalSession) Read(p []byte) (int, error) {
	if len(t.pending) == 0 {
		_, message, err := t.wsConn.ReadMessage()
		if err != nil {
			t.cancel()
			return 0, err
		}
		t.pending = message
		var msg TerminalMessage
		if err := json.Unmarshal(message, &msg); err == nil {
			if msg.Op == "resize" && msg.Cols > 0 && msg.Rows > 0 {
				t.pending = nil
				select {
				case t.sizeChan <- remotecommand.TerminalSize{Width: msg.Cols, Height: msg.Rows}:
				case <-t.ctx.Done():
				}
				return 0, nil
			}
			if msg.Op == "stdin" || msg.Op == "" {
				t.pending = []byte(msg.Data)
			}
		}
	}
	n := copy(p, t.pending)
	t.pending = t.pending[n:]
	return n, nil
}

func (t *TerminalSession) Write(p []byte) (int, error) {
	return t.out.Write(p)
}

func (t *TerminalSession) Next() *remotecommand.TerminalSize {
	select {
	case size := <-t.sizeChan:
		return &size
	case <-t.ctx.Done():
		return nil
	}
}

// terminalScript 返回启动终端的脚本，shell 为空时优先用 bash。
// exec 失败会让 sh 直接退出，后面的 || 不会执行，所以要先确认 Shell 存在；没有就用 /bin/sh
func terminalScript(shell string) string {
	const fallback = "exec /bin/sh"
	script := "export TERM=xterm-256color; "
	name := strings.ToLower(shell)
	notice := ""
	switch name {
	case "sh":
		return script + fallback
	case "bash", "dash", "zsh":
		notice = fmt.Sprintf("echo '容器里没有 %s，已改用 sh'; ", name)
	default:
		name = "bash"
	}
	return script + fmt.Sprintf(`for s in %[1]s /bin/%[1]s; do p=$(command -v "$s") && exec "$p"; done; `, name) + notice + fallback
}

// isShellExit 判断 Shell 是不是自己退出的。exit 会带上最后一条命令的退出码，不是 0 也属于正常结束
func isShellExit(err error) bool {
	var exitErr utilexec.CodeExitError
	return errors.As(err, &exitErr)
}

// wsK8sPodExec 在线 Exec 终端 WebSocket 接口
func wsK8sPodExec(c *gin.Context) {
	sc := c.MustGet(common.GIN_CTX_CONFIG_CONFIG).(*config.ServerConfig)
	clusterName := c.Query("clusterName")
	namespace := c.Query("namespace")
	name := c.Query("name")
	container := c.Query("container")

	if clusterName == "" || namespace == "" || name == "" {
		common.FailWithMessage("clusterName、namespace 与 name 参数不能为空", c)
		return
	}

	wsConn, err := podExecUpgrader.Upgrade(c.Writer, c.Request, nil)
	if err != nil {
		sc.Logger.Error("WebSocket 握手失败", zap.Error(err))
		return
	}
	defer wsConn.Close()

	ctx, cancel := context.WithCancel(c.Request.Context())
	defer cancel()
	go keepWsAlive(ctx, wsConn)

	_, _, dbCluster, err := getClusterClientsetHelper(c, clusterName)
	if err != nil {
		_ = wsConn.WriteMessage(websocket.TextMessage, []byte("\r\n\x1b[31m获取集群客户端失败: "+err.Error()+"\x1b[0m\r\n"))
		return
	}

	// 终端是长连接，不能带集群配置里的请求超时
	restConfig, kSet, _, err := common.GenK8sClientSetByKubeconfigContent(dbCluster.KubeConfigContent, 0)
	if err != nil {
		_ = wsConn.WriteMessage(websocket.TextMessage, []byte("\r\n\x1b[31m生成 RESTConfig 失败: "+err.Error()+"\x1b[0m\r\n"))
		return
	}

	if container == "" {
		ctx, cancel := common.GenTimeoutContext(dbCluster.ActionTimeoutSeconds)
		p, err := kSet.CoreV1().Pods(namespace).Get(ctx, name, metav1.GetOptions{})
		cancel()
		if err == nil && p != nil && len(p.Spec.Containers) > 0 {
			container = p.Spec.Containers[0].Name
		}
	}

	cmdList := []string{"/bin/sh", "-c", terminalScript(c.Query("shell"))}

	req := kSet.CoreV1().RESTClient().Post().
		Resource("pods").
		Name(name).
		Namespace(namespace).
		SubResource("exec").
		VersionedParams(&v1.PodExecOptions{
			Container: container,
			Command:   cmdList,
			Stdin:     true,
			Stdout:    true,
			Stderr:    true,
			TTY:       true,
		}, scheme.ParameterCodec)

	exec, err := remotecommand.NewSPDYExecutor(restConfig, "POST", req.URL())
	if err != nil {
		_ = wsConn.WriteMessage(websocket.TextMessage, []byte("\r\n\x1b[31m创建 SPDY Terminal 执行器失败: "+err.Error()+"\x1b[0m\r\n"))
		return
	}

	session := newTerminalSession(ctx, cancel, wsConn)
	start := time.Now()
	err = exec.StreamWithContext(ctx, remotecommand.StreamOptions{
		Stdin:             session,
		Stdout:            session,
		Stderr:            session,
		Tty:               true,
		TerminalSizeQueue: session,
	})
	if err != nil && !isShellExit(err) {
		_ = wsConn.WriteMessage(websocket.TextMessage, []byte("\r\n\x1b[31mTerminal 会话结束: "+err.Error()+"\x1b[0m\r\n"))
	}
	// 记录是哪一方结束的，方便排查断开的原因
	sc.Logger.Info("Pod 终端会话结束", zap.String("cluster", clusterName), zap.String("namespace", namespace), zap.String("pod", name),
		zap.String("user", c.GetString(common.GIN_CTX_JWT_USER_NAME)), zap.Duration("duration", time.Since(start)),
		zap.Bool("browserClosed", ctx.Err() != nil), zap.Error(err))
	_ = wsConn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(time.Second))
}

// wsK8sPodWatch 类似于 kubectl get pod -w 的实时 Watch WebSocket 接口
func wsK8sPodWatch(c *gin.Context) {
	sc := c.MustGet(common.GIN_CTX_CONFIG_CONFIG).(*config.ServerConfig)
	clusterName := c.Query("clusterName")
	namespace := c.Query("namespace")

	if clusterName == "" {
		common.FailWithMessage("clusterName 参数不能为空", c)
		return
	}

	wsConn, err := podExecUpgrader.Upgrade(c.Writer, c.Request, nil)
	if err != nil {
		sc.Logger.Error("WebSocket Watch 握手失败", zap.Error(err))
		return
	}
	defer wsConn.Close()

	_, _, dbCluster, err := getClusterClientsetHelper(c, clusterName)
	if err != nil {
		sc.Logger.Error("获取集群 ClientSet 失败", zap.String("clusterName", clusterName), zap.Error(err))
		return
	}

	_, kSetStream, _, err := common.GenK8sClientSetByKubeconfigContent(dbCluster.KubeConfigContent, 0)
	if err != nil {
		sc.Logger.Error("生成 K8s Stream 客户端失败", zap.Error(err))
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go keepWsAlive(ctx, wsConn)

	go func() {
		for {
			if _, _, err := wsConn.ReadMessage(); err != nil {
				cancel()
				return
			}
		}
	}()

	// 1. 先 List 获取当前集群最新的 ResourceVersion
	podList, err := kSetStream.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		sc.Logger.Error("Watch 前获取 Pod 列表失败", zap.Error(err))
		_ = wsConn.WriteJSON(gin.H{"type": "ERROR", "message": "获取 Pod 列表失败: " + err.Error()})
		return
	}

	opts := metav1.ListOptions{
		ResourceVersion: podList.ResourceVersion,
	}

	watcher, err := kSetStream.CoreV1().Pods(namespace).Watch(ctx, opts)
	if err != nil {
		sc.Logger.Error("创建 Pod Watch 失败", zap.String("clusterName", clusterName), zap.String("namespace", namespace), zap.Error(err))
		_ = wsConn.WriteJSON(gin.H{"type": "ERROR", "message": "创建 Watch 失败: " + err.Error()})
		return
	}
	defer watcher.Stop()

	sc.Logger.Info("Pod Watch 成功建立并开启事件推送", zap.String("cluster", clusterName), zap.String("namespace", namespace))

	for {
		select {
		case <-ctx.Done():
			return
		case event, ok := <-watcher.ResultChan():
			if !ok {
				sc.Logger.Warn("Pod Watch Channel 已关闭", zap.String("cluster", clusterName))
				return
			}
			p, ok := event.Object.(*v1.Pod)
			if !ok || p == nil {
				continue
			}

			podObj := podConvert(p)
			if podObj == nil {
				continue
			}

			err := wsConn.WriteJSON(gin.H{
				"type": string(event.Type), // "ADDED" | "MODIFIED" | "DELETED"
				"pod":  podObj,
			})
			if err != nil {
				return
			}
		}
	}
}

// wsK8sPodLogs 类似于 kubectl logs -f 的 WebSocket 实时日志持续流接口
func wsK8sPodLogs(c *gin.Context) {
	sc := c.MustGet(common.GIN_CTX_CONFIG_CONFIG).(*config.ServerConfig)
	clusterName := c.Query("clusterName")
	namespace := c.Query("namespace")
	name := c.Query("name")
	container := c.Query("container")
	tailLinesStr := c.Query("tailLines")

	if clusterName == "" || namespace == "" || name == "" {
		common.FailWithMessage("clusterName、namespace 和 name 不能为空", c)
		return
	}

	wsConn, err := podExecUpgrader.Upgrade(c.Writer, c.Request, nil)
	if err != nil {
		sc.Logger.Error("WebSocket Logs 握手失败", zap.Error(err))
		return
	}
	defer wsConn.Close()

	_, _, dbCluster, err := getClusterClientsetHelper(c, clusterName)
	if err != nil {
		_ = wsConn.WriteMessage(websocket.TextMessage, []byte("获取集群配置失败: "+err.Error()))
		return
	}

	// 🚀 核心关键修复：建立 Timeout = 0 (无超时限制) 的 K8s ClientSet，防止 HTTP Client 30s 自动切断流
	_, kSetStream, _, err := common.GenK8sClientSetByKubeconfigContent(dbCluster.KubeConfigContent, 0)
	if err != nil {
		_ = wsConn.WriteMessage(websocket.TextMessage, []byte("生成 K8s Stream 客户端失败: "+err.Error()))
		return
	}

	tailLines := int64(200)
	if tailLinesStr != "" {
		if t, err := strconv.ParseInt(tailLinesStr, 10, 64); err == nil && t > 0 {
			tailLines = t
		}
	}

	if container == "" {
		ctx, cancel := common.GenTimeoutContext(dbCluster.ActionTimeoutSeconds)
		p, err := kSetStream.CoreV1().Pods(namespace).Get(ctx, name, metav1.GetOptions{})
		cancel()
		if err == nil && p != nil && len(p.Spec.Containers) > 0 {
			container = p.Spec.Containers[0].Name
		}
	}

	opts := &v1.PodLogOptions{
		Container: container,
		TailLines: &tailLines,
		Follow:    true,
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go keepWsAlive(ctx, wsConn)

	// 监听前端 WebSocket 关闭事件，实时释放 stream 连接
	go func() {
		for {
			if _, _, err := wsConn.ReadMessage(); err != nil {
				cancel()
				return
			}
		}
	}()

	req := kSetStream.CoreV1().Pods(namespace).GetLogs(name, opts)
	stream, err := req.Stream(ctx)
	if err != nil {
		sc.Logger.Error("获取 Pod 日志流失败", zap.String("pod", name), zap.Error(err))
		_ = wsConn.WriteMessage(websocket.TextMessage, []byte("获取 Pod 日志流失败: "+err.Error()))
		return
	}
	defer stream.Close()

	out := &wsTextWriter{conn: wsConn}
	buf := make([]byte, 2048)
	for {
		select {
		case <-ctx.Done():
			return
		default:
			n, err := stream.Read(buf)
			if n > 0 {
				_, err := out.Write(buf[:n])
				if err != nil {
					return
				}
			}
			if err != nil {
				if err != io.EOF {
					_ = wsConn.WriteMessage(websocket.TextMessage, []byte("\r\n[日志流结束: "+err.Error()+"]"))
				}
				return
			}
		}
	}
}

// @Summary      下载容器内部文件
// @Description  从 Pod 目标容器内导出并下载二进制或文本文件
// @Tags         k8s-pod
// @Produce      octet-stream
// @Param        clusterName query string true "K8s集群名称"
// @Param        namespace   query string true "命名空间"
// @Param        name        query string true "Pod名称"
// @Param        container   query string false "容器名称"
// @Param        path        query string true "目标文件路径"
// @Success      200 {file} file "文件下载流"
// @Router       /k8s/downloadK8sPodFile [get]
// @Security     Bearer
func downloadK8sPodFile(c *gin.Context) {
	sc := c.MustGet(common.GIN_CTX_CONFIG_CONFIG).(*config.ServerConfig)
	clusterName := c.Query("clusterName")
	namespace := c.Query("namespace")
	name := c.Query("name")
	container := c.Query("container")
	path := c.Query("path")

	if clusterName == "" || namespace == "" || name == "" || path == "" {
		common.FailWithMessage("clusterName、namespace、name 和 path 不能为空", c)
		return
	}

	kSet, _, dbCluster, err := getClusterClientsetHelper(c, clusterName)
	if err != nil {
		common.FailWithMessage("获取集群客户端失败: "+err.Error(), c)
		return
	}

	restConfig, _, _, err := common.GenK8sClientSetByKubeconfigContent(dbCluster.KubeConfigContent, dbCluster.ActionTimeoutSeconds)
	if err != nil {
		common.FailWithMessage("生成 RESTConfig 失败: "+err.Error(), c)
		return
	}

	if container == "" {
		ctx, cancel := common.GenTimeoutContext(dbCluster.ActionTimeoutSeconds)
		p, err := kSet.CoreV1().Pods(namespace).Get(ctx, name, metav1.GetOptions{})
		cancel()
		if err == nil && p != nil && len(p.Spec.Containers) > 0 {
			container = p.Spec.Containers[0].Name
		}
	}

	filename := filepath.Base(path)
	if filename == "" || filename == "." || filename == "/" {
		filename = "download_file"
	}

	cmdList := []string{"cat", path}

	req := kSet.CoreV1().RESTClient().Post().
		Resource("pods").
		Name(name).
		Namespace(namespace).
		SubResource("exec").
		VersionedParams(&v1.PodExecOptions{
			Container: container,
			Command:   cmdList,
			Stdin:     false,
			Stdout:    true,
			Stderr:    true,
			TTY:       false,
		}, scheme.ParameterCodec)

	exec, err := remotecommand.NewSPDYExecutor(restConfig, "POST", req.URL())
	if err != nil {
		sc.Logger.Error("创建文件下载 SPDY 执行器失败", zap.Error(err))
		common.FailWithMessage("创建文件下载执行器失败: "+err.Error(), c)
		return
	}

	var stderrBuf bytes.Buffer
	var stdoutBuf bytes.Buffer

	err = exec.Stream(remotecommand.StreamOptions{
		Stdout: &stdoutBuf,
		Stderr: &stderrBuf,
		Tty:    false,
	})

	if err != nil || stderrBuf.Len() > 0 {
		errMsg := stderrBuf.String()
		if errMsg == "" && err != nil {
			errMsg = err.Error()
		}
		sc.Logger.Error("容器文件读取失败", zap.String("path", path), zap.String("err", errMsg))
		common.FailWithMessage("容器文件读取失败: "+errMsg, c)
		return
	}

	c.Header("Content-Type", "application/octet-stream")
	c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s\"", filename))
	c.Data(200, "application/octet-stream", stdoutBuf.Bytes())
}

// execContainerCmdRaw 在容器内简易同步执行 Shell 命令并返回字节流
func execContainerCmdRaw(c *gin.Context, clusterName, namespace, podName, containerName string, cmdList []string, stdin io.Reader) ([]byte, []byte, error) {
	kSet, _, dbCluster, err := getClusterClientsetHelper(c, clusterName)
	if err != nil {
		return nil, nil, err
	}

	restConfig, _, _, err := common.GenK8sClientSetByKubeconfigContent(dbCluster.KubeConfigContent, dbCluster.ActionTimeoutSeconds)
	if err != nil {
		return nil, nil, err
	}

	if containerName == "" {
		ctx, cancel := common.GenTimeoutContext(dbCluster.ActionTimeoutSeconds)
		p, err := kSet.CoreV1().Pods(namespace).Get(ctx, podName, metav1.GetOptions{})
		cancel()
		if err == nil && p != nil && len(p.Spec.Containers) > 0 {
			containerName = p.Spec.Containers[0].Name
		}
	}

	req := kSet.CoreV1().RESTClient().Post().
		Resource("pods").
		Name(podName).
		Namespace(namespace).
		SubResource("exec").
		VersionedParams(&v1.PodExecOptions{
			Container: containerName,
			Command:   cmdList,
			Stdin:     stdin != nil,
			Stdout:    true,
			Stderr:    true,
			TTY:       false,
		}, scheme.ParameterCodec)

	exec, err := remotecommand.NewSPDYExecutor(restConfig, "POST", req.URL())
	if err != nil {
		return nil, nil, err
	}

	var stdoutBuf, stderrBuf bytes.Buffer
	err = exec.Stream(remotecommand.StreamOptions{
		Stdin:  stdin,
		Stdout: &stdoutBuf,
		Stderr: &stderrBuf,
		Tty:    false,
	})

	return stdoutBuf.Bytes(), stderrBuf.Bytes(), err
}

func isShellNotFoundError(err error, stderr []byte) bool {
	msg := string(stderr)
	if err != nil {
		msg += " " + err.Error()
	}
	return strings.Contains(msg, "stat /bin/sh") ||
		strings.Contains(msg, "stat /bin/bash") ||
		strings.Contains(msg, "exec: \"/bin/sh\"") ||
		strings.Contains(msg, "exec: \"/bin/bash\"") ||
		strings.Contains(msg, "exec: \"sh\"") ||
		strings.Contains(msg, "exec: \"bash\"") ||
		strings.Contains(msg, "executable file not found") ||
		strings.Contains(msg, "unable to start container process")
}

// execContainerShellCmd 智能尝试使用 /bin/sh, /bin/bash, sh, bash 执行 Shell 命令
func execContainerShellCmd(c *gin.Context, clusterName, namespace, podName, containerName string, cmdStr string, stdin io.Reader) ([]byte, []byte, error) {
	shells := [][]string{
		{"/bin/sh", "-c", cmdStr},
		{"/bin/bash", "-c", cmdStr},
		{"sh", "-c", cmdStr},
		{"bash", "-c", cmdStr},
	}

	var lastStdout, lastStderr []byte
	var lastErr error

	for _, shellCmd := range shells {
		stdout, stderr, err := execContainerCmdRaw(c, clusterName, namespace, podName, containerName, shellCmd, stdin)
		if err == nil {
			return stdout, stderr, nil
		}

		if isShellNotFoundError(err, stderr) {
			lastStdout = stdout
			lastStderr = stderr
			lastErr = err
			continue
		}

		return stdout, stderr, err
	}

	return lastStdout, lastStderr, lastErr
}

type PodFileItem struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	IsDir   bool   `json:"isDir"`
	Size    int64  `json:"size"`
	SizeStr string `json:"sizeStr"`
	Mode    string `json:"mode"`
	ModTime string `json:"modTime"`
}

func parseLsOutputLine(line, parentPath string) *PodFileItem {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "total ") {
		return nil
	}

	fields := strings.Fields(line)
	if len(fields) < 8 {
		return nil
	}

	mode := fields[0]
	isDir := strings.HasPrefix(mode, "d")

	// 找到文件名位置 (可能文件名包含空格)
	var name string
	var size int64
	var modTime string

	// ISO 时间格式 (2026-07-22 16:30) 属于 8 字段模式或更长
	if len(fields) >= 8 && strings.Contains(fields[5], "-") {
		_ = json.Unmarshal([]byte(fields[4]), &size)
		modTime = fields[5] + " " + fields[6]
		name = strings.Join(fields[7:], " ")
	} else if len(fields) >= 9 {
		_ = json.Unmarshal([]byte(fields[4]), &size)
		modTime = fields[5] + " " + fields[6] + " " + fields[7]
		name = strings.Join(fields[8:], " ")
	} else {
		name = fields[len(fields)-1]
	}

	if name == "." || name == ".." {
		return nil
	}

	// 处理符号链接 a -> b
	if strings.Contains(name, " -> ") {
		parts := strings.Split(name, " -> ")
		name = parts[0]
	}

	fullPath := filepath.ToSlash(filepath.Join(parentPath, name))

	sizeStr := "-"
	if !isDir {
		if size >= 1024*1024*1024 {
			sizeStr = fmt.Sprintf("%.2f GB", float64(size)/(1024*1024*1024))
		} else if size >= 1024*1024 {
			sizeStr = fmt.Sprintf("%.2f MB", float64(size)/(1024*1024))
		} else if size >= 1024 {
			sizeStr = fmt.Sprintf("%.2f KB", float64(size)/1024)
		} else {
			sizeStr = fmt.Sprintf("%d B", size)
		}
	}

	return &PodFileItem{
		Name:    name,
		Path:    fullPath,
		IsDir:   isDir,
		Size:    size,
		SizeStr: sizeStr,
		Mode:    mode,
		ModTime: modTime,
	}
}

// @Summary      获取容器内文件与目录列表
// @Description  在 Pod 目标容器内执行 ls 命令拉取目录下所有文件与子文件夹信息 (像 Kuboard 一样文件浏览器)
// @Tags         k8s-pod
// @Accept       json
// @Produce      json
// @Param        clusterName query string true "K8s集群名称"
// @Param        namespace   query string true "命名空间"
// @Param        name        query string true "Pod名称"
// @Param        container   query string false "容器名称"
// @Param        path        query string false "目标目录路径 (默认 /)"
// @Success      200 {object} common.BaseResp "成功返回文件与文件夹列表"
// @Router       /k8s/getK8sPodFileList [get]
// @Security     Bearer
func getK8sPodFileList(c *gin.Context) {
	clusterName := c.Query("clusterName")
	namespace := c.Query("namespace")
	name := c.Query("name")
	container := c.Query("container")
	targetPath := c.Query("path")

	if clusterName == "" || namespace == "" || name == "" {
		common.FailWithMessage("clusterName、namespace 和 name 不能为空", c)
		return
	}

	if targetPath == "" {
		targetPath = "/"
	}

	execPath := targetPath
	if execPath != "/" && !strings.HasSuffix(execPath, "/") {
		execPath = execPath + "/"
	}

	cmdStr := fmt.Sprintf("ls -laL --time-style=long-iso %[1]s || ls -laL %[1]s || ls -la --time-style=long-iso %[1]s || ls -la %[1]s || /bin/ls -la %[1]s || /usr/bin/ls -la %[1]s || busybox ls -la %[1]s", shellQuote(execPath))

	stdoutBytes, stderrBytes, err := execContainerShellCmd(c, clusterName, namespace, name, container, cmdStr, nil)
	if err != nil && len(stdoutBytes) == 0 {
		errMsg := string(stderrBytes)
		if errMsg == "" {
			errMsg = err.Error()
		}
		if isShellNotFoundError(err, stderrBytes) {
			common.FailWithMessage("容器未内置 Shell 环境(如 Distroless/Scratch 极简镜像)，无法在线浏览文件系统", c)
			return
		}
		if strings.Contains(errMsg, "ls: not found") || strings.Contains(errMsg, "ls: command not found") {
			common.FailWithMessage("容器内部缺少 ls 工具包，无法列出目录内容", c)
			return
		}
		common.FailWithMessage("读取容器目录失败: "+errMsg, c)
		return
	}

	output := string(stdoutBytes)
	lines := strings.Split(output, "\n")

	var dirs []*PodFileItem
	var files []*PodFileItem

	for _, line := range lines {
		item := parseLsOutputLine(line, targetPath)
		if item == nil {
			continue
		}
		if item.IsDir {
			dirs = append(dirs, item)
		} else {
			files = append(files, item)
		}
	}

	// 文件夹排在前面，文件排在后面
	allItems := append(dirs, files...)

	common.OkWithDetailed(gin.H{
		"path":  targetPath,
		"items": allItems,
		"total": len(allItems),
	}, "ok", c)
}

// @Summary      上传文件到容器内部
// @Description  上传本地文件写入到 Pod 目标容器指定的目录中
// @Tags         k8s-pod
// @Accept       multipart/form-data
// @Produce      json
// @Param        clusterName formData string true "K8s集群名称"
// @Param        namespace   formData string true "命名空间"
// @Param        name        formData string true "Pod名称"
// @Param        container   formData string false "容器名称"
// @Param        path        formData string false "目标目录路径"
// @Param        file        formData file   true "待上传的文件"
// @Success      200 {object} common.BaseResp "上传成功"
// @Router       /k8s/uploadK8sPodFile [post]
// @Security     Bearer
func uploadK8sPodFile(c *gin.Context) {
	sc := c.MustGet(common.GIN_CTX_CONFIG_CONFIG).(*config.ServerConfig)
	clusterName := c.PostForm("clusterName")
	namespace := c.PostForm("namespace")
	name := c.PostForm("name")
	container := c.PostForm("container")
	targetDir := c.PostForm("path")

	if clusterName == "" || namespace == "" || name == "" {
		common.FailWithMessage("clusterName、namespace 和 name 不能为空", c)
		return
	}

	if targetDir == "" {
		targetDir = "/"
	}

	fileHeader, err := c.FormFile("file")
	if err != nil {
		common.FailWithMessage("获取上传文件失败: "+err.Error(), c)
		return
	}

	fileStream, err := fileHeader.Open()
	if err != nil {
		common.FailWithMessage("打开上传文件流失败: "+err.Error(), c)
		return
	}
	defer fileStream.Close()

	destFilePath := filepath.ToSlash(filepath.Join(targetDir, fileHeader.Filename))
	cmdStr := "cat > " + shellQuote(destFilePath)

	_, stderrBytes, err := execContainerShellCmd(c, clusterName, namespace, name, container, cmdStr, fileStream)
	if err != nil || len(stderrBytes) > 0 {
		errMsg := string(stderrBytes)
		if errMsg == "" && err != nil {
			errMsg = err.Error()
		}
		if isShellNotFoundError(err, stderrBytes) {
			common.FailWithMessage("容器未内置 Shell 环境(如 Distroless/Scratch 极简镜像)，无法上传文件", c)
			return
		}
		sc.Logger.Error("文件写入容器失败", zap.String("dest", destFilePath), zap.Error(err))
		common.FailWithMessage("上传文件到容器失败: "+errMsg, c)
		return
	}

	common.OkWithMessage(fmt.Sprintf("文件 [%s] 成功上传至容器 %s", fileHeader.Filename, destFilePath), c)
}

// @Summary      删除容器内部文件或目录
// @Description  删除 Pod 目标容器指定的单文件或递归删除目录 (禁止删除根目录/)
// @Tags         k8s-pod
// @Accept       json
// @Produce      json
// @Param        data body object true "删除请求参数(clusterName, namespace, name, container, path)"
// @Success      200 {object} common.BaseResp "删除成功"
// @Router       /k8s/deleteK8sPodFile [post]
// @Security     Bearer
func deleteK8sPodFile(c *gin.Context) {
	sc := c.MustGet(common.GIN_CTX_CONFIG_CONFIG).(*config.ServerConfig)
	var reqObj struct {
		ClusterName string `json:"clusterName"`
		Namespace   string `json:"namespace"`
		Name        string `json:"name"`
		Container   string `json:"container"`
		Path        string `json:"path"`
	}

	if err := c.ShouldBindJSON(&reqObj); err != nil {
		common.FailWithMessage("解析参数失败: "+err.Error(), c)
		return
	}

	if reqObj.ClusterName == "" || reqObj.Namespace == "" || reqObj.Name == "" || reqObj.Path == "" {
		common.FailWithMessage("clusterName、namespace、name 和 path 不能为空", c)
		return
	}

	if reqObj.Path == "/" || reqObj.Path == "/*" {
		common.FailWithMessage("禁止直接删除根目录 /", c)
		return
	}

	cmdStr := "rm -rf " + shellQuote(reqObj.Path)

	_, stderrBytes, err := execContainerShellCmd(c, reqObj.ClusterName, reqObj.Namespace, reqObj.Name, reqObj.Container, cmdStr, nil)
	if err != nil || len(stderrBytes) > 0 {
		errMsg := string(stderrBytes)
		if errMsg == "" && err != nil {
			errMsg = err.Error()
		}
		if isShellNotFoundError(err, stderrBytes) {
			common.FailWithMessage("容器未内置 Shell 环境(如 Distroless/Scratch 极简镜像)，无法删除文件", c)
			return
		}
		sc.Logger.Error("删除容器文件失败", zap.String("path", reqObj.Path), zap.Error(err))
		common.FailWithMessage("删除容器文件失败: "+errMsg, c)
		return
	}

	common.OkWithMessage(fmt.Sprintf("容器文件 [%s] 已删除", reqObj.Path), c)
}

// podFileReadLimit 在线查看文件时最多读取的字节数
const podFileReadLimit = 512 * 1024

// podFileText 把读到的内容转成文本，并标出内容是否不完整、是否不是文本
func podFileText(data []byte) (content string, truncated, binary bool) {
	if len(data) > podFileReadLimit {
		data, truncated = data[:podFileReadLimit], true
		// 上限可能落在一个多字节字符中间，去掉末尾的半个字符
		for i := 0; i < utf8.UTFMax-1 && !utf8.Valid(data); i++ {
			data = data[:len(data)-1]
		}
	}
	return string(data), truncated, !utf8.Valid(data)
}

// shellQuote 把路径转成一个安全的 Shell 参数，路径里有单引号也不会被当成命令
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// @Summary      在线预览容器内文本文件
// @Description  获取 Pod 目标容器内文本文件内容 (限制最大 512KB)
// @Tags         k8s-pod
// @Accept       json
// @Produce      json
// @Param        clusterName query string true "K8s集群名称"
// @Param        namespace   query string true "命名空间"
// @Param        name        query string true "Pod名称"
// @Param        container   query string false "容器名称"
// @Param        path        query string true "目标文件路径"
// @Success      200 {object} common.BaseResp "成功返回文件内容"
// @Router       /k8s/readK8sPodFileContent [get]
// @Security     Bearer
func readK8sPodFileContent(c *gin.Context) {
	clusterName := c.Query("clusterName")
	namespace := c.Query("namespace")
	name := c.Query("name")
	container := c.Query("container")
	targetPath := c.Query("path")

	if clusterName == "" || namespace == "" || name == "" || targetPath == "" {
		common.FailWithMessage("clusterName、namespace、name 和 path 不能为空", c)
		return
	}

	// 多读一个字节，用来判断文件是否超出上限
	cmdStr := fmt.Sprintf("if [ -d %[1]s ]; then echo 'K8S_ERR_IS_DIR'; else head -c %[2]d %[1]s || cat %[1]s; fi", shellQuote(targetPath), podFileReadLimit+1)

	stdoutBytes, stderrBytes, err := execContainerShellCmd(c, clusterName, namespace, name, container, cmdStr, nil)
	outStr := strings.TrimSpace(string(stdoutBytes))
	if outStr == "K8S_ERR_IS_DIR" {
		common.FailWithMessage("该路径是一个目录或指向目录的软链接，无法作为文本读取，请点击【打开】进入目录", c)
		return
	}

	if err != nil && len(stdoutBytes) == 0 {
		errMsg := string(stderrBytes)
		if errMsg == "" {
			errMsg = err.Error()
		}
		if isShellNotFoundError(err, stderrBytes) {
			common.FailWithMessage("容器未内置 Shell 环境(如 Distroless/Scratch 极简镜像)，无法读取文件内容", c)
			return
		}
		common.FailWithMessage("读取文件内容失败: "+errMsg, c)
		return
	}

	content, truncated, binary := podFileText(stdoutBytes)
	common.OkWithDetailed(gin.H{
		"path":      targetPath,
		"content":   content,
		"truncated": truncated, // 只读了前面一部分，不能再保存回去
		"binary":    binary,    // 不是 UTF-8 文本，保存会损坏内容
	}, "ok", c)
}

// @Summary      在线修改保存容器内文本文件
// @Description  修改并覆盖 Pod 目标容器内的文本文件内容
// @Tags         k8s-pod
// @Accept       json
// @Produce      json
// @Param        data body object true "保存内容请求体(clusterName, namespace, name, container, path, content)"
// @Success      200 {object} common.BaseResp "保存成功"
// @Router       /k8s/saveK8sPodFileContent [post]
// @Security     Bearer
func saveK8sPodFileContent(c *gin.Context) {
	sc := c.MustGet(common.GIN_CTX_CONFIG_CONFIG).(*config.ServerConfig)
	var reqObj struct {
		ClusterName string `json:"clusterName"`
		Namespace   string `json:"namespace"`
		Name        string `json:"name"`
		Container   string `json:"container"`
		Path        string `json:"path"`
		Content     string `json:"content"`
	}

	if err := c.ShouldBindJSON(&reqObj); err != nil {
		common.FailWithMessage("解析参数失败: "+err.Error(), c)
		return
	}

	if reqObj.ClusterName == "" || reqObj.Namespace == "" || reqObj.Name == "" || reqObj.Path == "" {
		common.FailWithMessage("clusterName、namespace、name 和 path 不能为空", c)
		return
	}

	cmdStr := "cat > " + shellQuote(reqObj.Path)

	reader := strings.NewReader(reqObj.Content)
	_, stderrBytes, err := execContainerShellCmd(c, reqObj.ClusterName, reqObj.Namespace, reqObj.Name, reqObj.Container, cmdStr, reader)
	if err != nil || len(stderrBytes) > 0 {
		errMsg := string(stderrBytes)
		if errMsg == "" && err != nil {
			errMsg = err.Error()
		}
		if isShellNotFoundError(err, stderrBytes) {
			common.FailWithMessage("容器未内置 Shell 环境(如 Distroless/Scratch 极简镜像)，无法保存文件", c)
			return
		}
		sc.Logger.Error("保存容器文件内容失败", zap.String("path", reqObj.Path), zap.Error(err))
		common.FailWithMessage("保存容器文件失败: "+errMsg, c)
		return
	}

	common.OkWithMessage(fmt.Sprintf("文件 [%s] 内容修改保存成功", reqObj.Path), c)
}
