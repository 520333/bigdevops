package view_server

import (
	"bigdevops/src/cache"
	"bigdevops/src/common"
	"bigdevops/src/config"
	"bigdevops/src/models"
	"context"
	"errors"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	v1 "k8s.io/api/core/v1"
)

// canAccessJenkinsJob 判断用户能否查看或操作某个 Job。项目和环境以数据库记录为准，不信任请求里带的值。
// needBuild 为 true 时要求有构建权限。没有指定目录且有同名 Job 时，每一个都要有权限
func canAccessJenkinsJob(user *models.SystemUser, superRole string, instanceID uint, jobName, folder string, needBuild bool) (bool, error) {
	if models.IsUserSuperRole(user, superRole) {
		return true, nil
	}
	folder, shortName, fullName := parseFolderAndJobName(folder, jobName)
	var jobs []*models.JenkinsJob
	if err := models.Db.Where("instance_id = ? AND name IN ?", instanceID, []string{shortName, fullName}).Find(&jobs).Error; err != nil {
		return false, err
	}
	matched := false
	for _, job := range jobs {
		if folder != "" && job.ProjectName != folder {
			continue
		}
		if !models.CheckJobOperationPermission(user, superRole, job.ProjectName, job.DeployEnv, job.Name, needBuild) {
			return false, nil
		}
		matched = true
	}
	return matched, nil
}

// requireJenkinsJob 没有权限时直接返回错误，调用方应立即结束
func requireJenkinsJob(c *gin.Context, instanceID uint, jobName, folder string, needBuild bool) bool {
	sc := c.MustGet(common.GIN_CTX_CONFIG_CONFIG).(*config.ServerConfig)
	user, err := models.GetUserByUsername(c.GetString(common.GIN_CTX_JWT_USER_NAME))
	if err != nil {
		common.ReqBadFailWithMessage("用户校验失败", c)
		return false
	}
	ok, err := canAccessJenkinsJob(user, sc.SuperRoleName, instanceID, jobName, folder, needBuild)
	if err != nil {
		common.ReqBadFailWithMessage("查询服务权限失败，请稍后重试", c)
		return false
	}
	if !ok {
		action := "查看"
		if needBuild {
			action = "操作"
		}
		common.Req403WithMessage("你没有"+action+"服务 "+jobName+" 的权限", c)
	}
	return ok
}

// requireJenkinsJobUpdate 新建或修改 Job 时，原来的项目环境和改后的项目环境都要有权限
func requireJenkinsJobUpdate(c *gin.Context, sc *config.ServerConfig, req createOrUpdateJobReq, name, folder string) bool {
	user, err := models.GetUserByUsername(c.GetString(common.GIN_CTX_JWT_USER_NAME))
	if err != nil {
		common.ReqBadFailWithMessage("用户校验失败", c)
		return false
	}
	if models.IsUserSuperRole(user, sc.SuperRoleName) {
		return true
	}
	allowed := models.CheckJobOperationPermission(user, sc.SuperRoleName, folder, req.DeployEnv, name, true)
	var jobs []*models.JenkinsJob
	err = models.Db.Where("id = ? OR (instance_id = ? AND name = ? AND project_name = ?)", req.ID, req.InstanceID, name, folder).Find(&jobs).Error
	if err != nil {
		common.ReqBadFailWithMessage("查询服务权限失败，请稍后重试", c)
		return false
	}
	for _, job := range jobs {
		allowed = allowed && models.CheckJobOperationPermission(user, sc.SuperRoleName, job.ProjectName, job.DeployEnv, job.Name, true)
	}
	if !allowed {
		common.Req403WithMessage("你没有在该项目和环境下保存服务 "+name+" 的权限", c)
	}
	return allowed
}

// isServiceLogPath 只允许读服务自己的日志：基线里配置的日志所在目录，或路径中有以服务名命名的目录。
// Agent 权限较高，不限制的话可以读到主机上的任意文件
func isServiceLogPath(logPath, configured, service string) bool {
	if !path.IsAbs(logPath) || path.Clean(logPath) != logPath {
		return false
	}
	if configured != "" && logPath == path.Clean(configured) {
		return true
	}
	if !strings.Contains(path.Base(logPath), ".log") && !strings.HasSuffix(logPath, ".out") {
		return false
	}
	dir := path.Dir(logPath)
	if configured != "" && dir == path.Dir(path.Clean(configured)) {
		return true
	}
	for _, part := range strings.Split(dir, "/") {
		if service != "" && part == service {
			return true
		}
	}
	return false
}

// checkBaselineLogAccess 实时日志的权限检查，返回不能查看的原因，空表示可以查看
func checkBaselineLogAccess(user *models.SystemUser, superRole string, instanceID uint, jobName, folder, runtimeType, logPath string) string {
	if models.IsUserSuperRole(user, superRole) {
		return ""
	}
	if instanceID == 0 || jobName == "" {
		return "缺少服务信息，请刷新页面后重试"
	}
	ok, err := canAccessJenkinsJob(user, superRole, instanceID, jobName, folder, false)
	if err != nil {
		return "查询服务权限失败，请稍后重试"
	}
	if !ok {
		return "你没有查看服务 " + jobName + " 的权限"
	}
	if runtimeType != "bin" || logPath == "" {
		return ""
	}
	folder, name, _ := parseFolderAndJobName(folder, jobName)
	var job models.JenkinsJob
	q := models.Db.Where("instance_id = ? AND name = ?", instanceID, name)
	if folder != "" {
		q = q.Where("project_name = ?", folder)
	}
	if err := q.First(&job).Error; err != nil {
		return "没有找到服务 " + jobName
	}
	if !isServiceLogPath(logPath, job.LogPath, name) {
		return "只能查看该服务自己的日志，其他路径请先在服务基线里配置日志路径"
	}
	return ""
}

const agentLogPort = "9091"

var ipv4Regex = regexp.MustCompile(`\d{1,3}(?:\.\d{1,3}){3}`)

// checkAgentLogTarget 检查主机和容器是否属于该服务，以 Jenkins 任务配置为准：
// 主机必须出现在任务配置里，容器必须和服务同名或是任务参数里配置的容器名。返回拒绝原因，空表示允许
func checkAgentLogTarget(configXML, jobName, folder, runtimeType, hostIP, grpcPort, containerName string) string {
	if grpcPort != agentLogPort {
		return "不支持自定义 Agent 端口"
	}
	if !slices.Contains(ipv4Regex.FindAllString(configXML, -1), hostIP) {
		return "主机 " + hostIP + " 不在服务 " + jobName + " 的流水线配置里，请先把它加到目标主机参数"
	}
	if runtimeType != "docker" {
		return ""
	}
	if _, service, _ := parseFolderAndJobName(folder, jobName); containerName == service {
		return ""
	}
	for _, p := range parseJenkinsXmlParams(configXML) {
		name := strings.ToLower(p.Name)
		if (strings.Contains(name, "容器名") || strings.Contains(name, "container")) &&
			containerName != "" && (containerName == p.DefaultValue || slices.Contains(p.Choices, containerName)) {
			return ""
		}
	}
	return "容器 " + containerName + " 不属于服务 " + jobName + "，不能查看它的日志"
}

// checkAgentLogAccess 主机进程和 Docker 日志：读取服务的 Jenkins 配置，检查请求的主机和容器
func checkAgentLogAccess(c *gin.Context, user *models.SystemUser, superRole string, instanceID uint, runtimeType, hostIP, grpcPort, containerName string) string {
	if models.IsUserSuperRole(user, superRole) {
		return ""
	}
	jobName, folder := c.Query("jobName"), c.Query("folder")
	configXML, err := loadJobConfig(c, instanceID, jobName, folder)
	if err != nil {
		return "读取服务的 Jenkins 配置失败，无法确认主机是否属于该服务，请稍后重试"
	}
	return checkAgentLogTarget(configXML, jobName, folder, runtimeType, hostIP, grpcPort, containerName)
}

func loadJobConfig(c *gin.Context, instanceID uint, jobName, folder string) (string, error) {
	jcVal, ok := c.Get(common.GIN_CTX_JENKINS_CACHE)
	if !ok {
		return "", errors.New("Jenkins 连接还没有初始化")
	}
	client := jcVal.(*cache.JenkinsCache).GetJenkinsClientById(instanceID)
	if client == nil {
		return "", errors.New("Jenkins 实例连接失败")
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Second)
	defer cancel()
	job, err := getJenkinsJobHelper(ctx, client, jobName, folder)
	if err != nil {
		return "", err
	}
	return job.GetConfig(ctx)
}

// checkClusterLogAccess K8s 日志只能看服务部署到的集群，以流水线的集群参数为准。返回拒绝原因，空表示允许
func checkClusterLogAccess(c *gin.Context, user *models.SystemUser, superRole string, instanceID uint, clusterName string) string {
	if models.IsUserSuperRole(user, superRole) {
		return ""
	}
	jobName, folder := c.Query("jobName"), c.Query("folder")
	configXML, err := loadJobConfig(c, instanceID, jobName, folder)
	if err != nil {
		return "读取服务的 Jenkins 配置失败，无法确认集群是否属于该服务，请稍后重试"
	}
	if !slices.Contains(jobClusters(configXML), clusterName) {
		return "集群 " + clusterName + " 不在服务 " + jobName + " 的流水线配置里，请检查流水线的 CLUSTER 参数"
	}
	return ""
}

// jobClusters 流水线集群参数（CLUSTER、目标集群等）里的全部可选值
func jobClusters(configXML string) []string {
	var clusters []string
	for _, p := range parseJenkinsXmlParams(configXML) {
		name := strings.ToLower(p.Name)
		if !strings.Contains(name, "cluster") && !strings.Contains(name, "集群") {
			continue
		}
		for _, value := range append(p.Choices, p.DefaultValue) {
			for _, v := range strings.Split(value, ",") {
				if v = strings.TrimSpace(v); v != "" {
					clusters = append(clusters, v)
				}
			}
		}
	}
	return clusters
}

// checkServicePodAccess 检查 Pod 是否属于该服务，返回拒绝原因，空字符串表示允许。
// 只看集群里的真实 Pod，不信任请求里带的名称；服务本身的权限由 checkBaselineLogAccess 检查
func checkServicePodAccess(user *models.SystemUser, superRole, jobName, folder string, p *v1.Pod) string {
	if models.IsUserSuperRole(user, superRole) {
		return ""
	}
	_, service, _ := parseFolderAndJobName(folder, jobName)
	workload := podWorkloadName(p)
	if service != "" && workload == service {
		return ""
	}
	denied := "Pod " + p.Name + " 不属于服务 " + jobName + "，不能查看它的日志"
	// Deployment 名称和服务名不一致时，允许 app 标签相同，或名称是"服务名-后缀"
	if service == "" || (p.Labels["app"] != service && p.Labels["app.kubernetes.io/name"] != service &&
		!strings.HasPrefix(workload, service+"-")) {
		return denied
	}
	// 但它如果是另一个已登记的服务，就不能从这里查看
	var count int64
	if err := models.Db.Model(&models.JenkinsJob{}).Where("name = ?", workload).Count(&count).Error; err != nil {
		return "查询服务权限失败，请稍后重试"
	}
	if count > 0 {
		return denied
	}
	return ""
}
