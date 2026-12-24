package view_server

import (
	"bigdevops/src/common"
	"bigdevops/src/config"
	"bigdevops/src/models"
	"fmt"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
	"gorm.io/gorm"
)

const (
	dashboardListLimit   = 5
	dashboardRecentLimit = 8
	dashboardDrillLimit  = 200
)

// DashboardTaskItem 工单
type DashboardTaskItem struct {
	ID          uint      `json:"id"`
	Title       string    `json:"title"`
	Status      string    `json:"status"`
	Creator     string    `json:"creator"`
	CurrentNode string    `json:"currentNode"`
	CreateTime  time.Time `json:"createTime"`
}

// DashboardOrders 工单列表（只含最近几条）和总数
type DashboardOrders struct {
	Total int64               `json:"total"`
	Items []DashboardTaskItem `json:"items"`
}

// DashboardTrendDay 某一天的构建数，other 为已中止、不稳定等
type DashboardTrendDay struct {
	Date    string `json:"date"`
	Success int    `json:"success"`
	Failure int    `json:"failure"`
	Other   int    `json:"other"`
}

// DashboardBuildItem 一次构建，或某个服务的最近一次构建
type DashboardBuildItem struct {
	JobID       uint       `json:"jobId"`
	InstanceID  uint       `json:"instanceId"`
	Name        string     `json:"name"`
	ProjectName string     `json:"projectName"`
	DeployEnv   string     `json:"deployEnv"`
	BuildNumber int64      `json:"buildNumber"`
	Result      string     `json:"result"`
	StartTime   *time.Time `json:"startTime"`
	Duration    int64      `json:"duration"`
}

// DashboardAdminStats 仅管理员可见的全局数字
type DashboardAdminStats struct {
	EcsTotal       int64 `json:"ecsTotal"`
	K8sTotal       int64 `json:"k8sTotal"`
	AlertActive    int64 `json:"alertActive"`
	AlertUnclaimed int64 `json:"alertUnclaimed"`
}

// DashboardOverviewResp 工作台总览
type DashboardOverviewResp struct {
	IsAdmin       bool                 `json:"isAdmin"`
	Admin         *DashboardAdminStats `json:"admin,omitempty"`
	Approval      DashboardOrders      `json:"approval"`
	Action        DashboardOrders      `json:"action"`
	Mine          DashboardOrders      `json:"mine"`
	MineActive    int64                `json:"mineActive"`
	ServiceStatus map[string]int64     `json:"serviceStatus"`
	Trend         []DashboardTrendDay  `json:"trend"`
	RecentBuilds  []DashboardBuildItem `json:"recentBuilds"`
	BuildSyncedAt int64                `json:"buildSyncedAt"`
}

// getDashboardOverviewData 工作台总览
//
// 默认返回总览，days=7|30 指定趋势天数。以下两种明细也走这个地址，已有角色不需要重新授权：
//   - view=builds   构建记录，可用 date(2006-01-02)、result、jobId、env、project 过滤
//   - view=services 当前状态为 result 的服务
//   - view=efficiency 效能度量，见 api_efficiency.go
func getDashboardOverviewData(c *gin.Context) {
	sc := c.MustGet(common.GIN_CTX_CONFIG_CONFIG).(*config.ServerConfig)
	userName := c.MustGet(common.GIN_CTX_JWT_USER_NAME).(string)
	dbUser, err := models.GetUserByUsername(userName)
	if err != nil || dbUser == nil {
		common.ReqBadFailWithMessage("用户身份校验失败", c)
		return
	}

	// 构建数据的可见范围和服务基线页面一致
	jobs := func() *gorm.DB {
		q, ok := models.FilterJobsByPermission(models.Db.Model(&models.JenkinsJob{}), dbUser, sc.SuperRoleName)
		if !ok {
			return models.Db.Model(&models.JenkinsJob{}).Where("1 = 0")
		}
		return q
	}

	var resp interface{}
	switch c.Query("view") {
	case "builds":
		var day time.Time
		if s := c.Query("date"); s != "" {
			if day, err = time.ParseInLocation(time.DateOnly, s, time.Local); err != nil {
				common.ReqBadFailWithMessage("日期格式不正确", c)
				return
			}
		}
		scoped := func() *gorm.DB {
			q := jobs()
			if id := c.Query("jobId"); id != "" {
				q = q.Where("id = ?", id)
			}
			if env, ok := c.GetQuery("env"); ok && env != "" {
				q = q.Where("deploy_env = ?", env)
			}
			if project := c.Query("project"); project != "" {
				q = q.Where("project_name = ?", project)
			}
			return q
		}
		resp, err = dashboardBuilds(scoped, day, c.Query("result"), dashboardDrillLimit)
	case "efficiency":
		days, _ := strconv.Atoi(c.Query("days"))
		env, envSet := c.GetQuery("env")
		if !envSet {
			env = efficiencyAutoEnv
		}
		resp, err = efficiencyOverview(jobs, days, env, c.Query("project"), time.Now())
	case "services":
		resp, err = dashboardServices(jobs, c.Query("result"))
	default:
		days, _ := strconv.Atoi(c.Query("days"))
		if days != 30 {
			days = 7
		}
		resp, err = dashboardOverview(dbUser, sc.SuperRoleName, jobs, days)
	}
	if err != nil {
		sc.Logger.Error("工作台数据查询失败", zap.String("user", userName), zap.Error(err))
		common.ReqBadFailWithMessage("工作台数据查询失败，请稍后重试", c)
		return
	}
	common.OkWithDetailed(resp, "获取成功", c)
}

func dashboardOverview(user *models.SystemUser, superRole string, jobs func() *gorm.DB, days int) (*DashboardOverviewResp, error) {
	resp := &DashboardOverviewResp{
		IsAdmin:       models.IsUserSuperRole(user, superRole),
		BuildSyncedAt: models.GetJenkinsBuildSyncedAt(),
	}
	flowNodes := []string{fmt.Sprintf("用户@%s", user.Username), user.Username}
	for _, r := range user.ActiveRoles() {
		if r.RoleValue == "ops" || r.RoleValue == "k8s_admin" {
			resp.IsAdmin = true
		}
		flowNodes = append(flowNodes, fmt.Sprintf("组@%s", r.RoleName), r.RoleName)
	}

	orders := func() *gorm.DB { return models.Db.Model(&models.WorkOrderInstance{}) }
	inProgress := []string{common.WORKORDER_INSTANCE_PENDINGAPPROVAL, common.WORKORDER_INSTANCE_PENDING_ACTION}
	var err error
	if resp.Approval, err = dashboardOrders(func() *gorm.DB {
		return orders().Where("status = ? AND current_flow_node IN ?", common.WORKORDER_INSTANCE_PENDINGAPPROVAL, flowNodes)
	}); err != nil {
		return nil, err
	}
	if resp.Action, err = dashboardOrders(func() *gorm.DB {
		return orders().Where("status = ? AND current_flow_node IN ?", common.WORKORDER_INSTANCE_PENDING_ACTION, flowNodes)
	}); err != nil {
		return nil, err
	}
	if resp.Mine, err = dashboardOrders(func() *gorm.DB { return orders().Where("user_id = ?", user.ID) }); err != nil {
		return nil, err
	}
	if err = orders().Where("user_id = ? AND status IN ?", user.ID, inProgress).Count(&resp.MineActive).Error; err != nil {
		return nil, err
	}

	if resp.IsAdmin {
		if resp.Admin, err = dashboardAdminStats(); err != nil {
			return nil, err
		}
	}
	if resp.ServiceStatus, err = dashboardServiceStatus(jobs); err != nil {
		return nil, err
	}
	if resp.Trend, err = dashboardTrend(jobs, days, time.Now()); err != nil {
		return nil, err
	}
	resp.RecentBuilds, err = dashboardBuilds(jobs, time.Time{}, "", dashboardRecentLimit)
	return resp, err
}

func dashboardOrders(query func() *gorm.DB) (DashboardOrders, error) {
	res := DashboardOrders{Items: make([]DashboardTaskItem, 0)}
	if err := query().Count(&res.Total).Error; err != nil {
		return res, err
	}
	var list []*models.WorkOrderInstance
	if err := query().Order("id DESC").Limit(dashboardListLimit).Find(&list).Error; err != nil {
		return res, err
	}
	for _, o := range list {
		item := DashboardTaskItem{ID: o.ID, Title: o.Title, Status: o.Status, CurrentNode: o.CurrentFlowNode, CreateTime: o.CreatedAt}
		if u, _ := models.GetUserById(int(o.UserID)); u != nil {
			item.Creator = u.RealName
			if item.Creator == "" {
				item.Creator = u.Username
			}
		}
		res.Items = append(res.Items, item)
	}
	return res, nil
}

func dashboardAdminStats() (*DashboardAdminStats, error) {
	s := &DashboardAdminStats{}
	alerts := func(statuses []string) *gorm.DB {
		return models.Db.Model(&models.MonitorAlertManagerEvent{}).Where("status IN ?", statuses)
	}
	for _, item := range []struct {
		query *gorm.DB
		count *int64
	}{
		{models.Db.Model(&models.ResourceEcs{}), &s.EcsTotal},
		{models.Db.Model(&models.K8sCluster{}), &s.K8sTotal},
		{alerts(models.AlertActiveStatuses), &s.AlertActive},
		{alerts([]string{common.MONITOR_ALERT_STATUS_FIRING, common.MONITOR_ALERT_STATUS_UPGRADED}), &s.AlertUnclaimed},
	} {
		if err := item.query.Count(item.count).Error; err != nil {
			return nil, err
		}
	}
	return s, nil
}

func dashboardServiceStatus(jobs func() *gorm.DB) (map[string]int64, error) {
	var rows []struct {
		Status string
		Total  int64
	}
	if err := jobs().Select("status, COUNT(*) AS total").Group("status").Scan(&rows).Error; err != nil {
		return nil, err
	}
	res := make(map[string]int64)
	for _, r := range rows {
		if r.Status == "" {
			r.Status = "NOT_BUILT"
		}
		res[r.Status] += r.Total
	}
	return res, nil
}

func dashboardTrend(jobs func() *gorm.DB, days int, now time.Time) ([]DashboardTrendDay, error) {
	first := time.Date(now.Year(), now.Month(), now.Day()-days+1, 0, 0, 0, 0, now.Location())
	trend := make([]DashboardTrendDay, days)
	index := make(map[string]int, days)
	for i := range trend {
		trend[i].Date = first.AddDate(0, 0, i).Format(time.DateOnly)
		index[trend[i].Date] = i
	}

	var records []models.JenkinsBuildRecord
	if err := models.Db.Select("start_time", "result").
		Where("start_time >= ? AND result <> ?", first, models.JenkinsStatusBuilding).
		Where("job_id IN (?)", jobs().Select("id")).Find(&records).Error; err != nil {
		return nil, err
	}
	// 按服务器时区分天，不依赖数据库的时区设置
	for _, r := range records {
		i, ok := index[r.StartTime.In(now.Location()).Format(time.DateOnly)]
		if !ok {
			continue
		}
		switch r.Result {
		case "SUCCESS":
			trend[i].Success++
		case "FAILURE":
			trend[i].Failure++
		default:
			trend[i].Other++
		}
	}
	return trend, nil
}

func dashboardBuilds(jobs func() *gorm.DB, day time.Time, result string, limit int) ([]DashboardBuildItem, error) {
	q := models.Db.Where("job_id IN (?)", jobs().Select("id"))
	if !day.IsZero() {
		q = q.Where("start_time >= ? AND start_time < ?", day, day.AddDate(0, 0, 1))
	}
	if result != "" {
		q = q.Where("result = ?", result)
	}
	var records []models.JenkinsBuildRecord
	if err := q.Order("start_time DESC").Limit(limit).Find(&records).Error; err != nil {
		return nil, err
	}

	ids := make([]uint, 0, len(records))
	for _, r := range records {
		ids = append(ids, r.JobID)
	}
	var list []*models.JenkinsJob
	if err := models.Db.Where("id IN ?", ids).Find(&list).Error; err != nil {
		return nil, err
	}
	byID := make(map[uint]*models.JenkinsJob, len(list))
	for _, j := range list {
		byID[j.ID] = j
	}
	items := make([]DashboardBuildItem, 0, len(records))
	for _, r := range records {
		j := byID[r.JobID]
		if j == nil {
			continue
		}
		item := newDashboardBuildItem(j)
		start := r.StartTime
		item.BuildNumber, item.Result, item.StartTime, item.Duration = r.BuildNumber, r.Result, &start, r.Duration
		items = append(items, item)
	}
	return items, nil
}

func dashboardServices(jobs func() *gorm.DB, result string) ([]DashboardBuildItem, error) {
	q := jobs()
	if result == "NOT_BUILT" {
		q = q.Where("status IN ? OR status IS NULL", []string{"", result})
	} else if result != "" {
		q = q.Where("status = ?", result)
	}
	var list []*models.JenkinsJob
	if err := q.Order("last_build_time DESC").Limit(dashboardDrillLimit).Find(&list).Error; err != nil {
		return nil, err
	}
	items := make([]DashboardBuildItem, 0, len(list))
	for _, j := range list {
		items = append(items, newDashboardBuildItem(j))
	}
	return items, nil
}

func newDashboardBuildItem(j *models.JenkinsJob) DashboardBuildItem {
	return DashboardBuildItem{
		JobID: j.ID, InstanceID: j.InstanceID, Name: j.Name, ProjectName: j.ProjectName, DeployEnv: j.DeployEnv,
		BuildNumber: j.Count, Result: j.Status, StartTime: j.LastBuildTime,
	}
}
