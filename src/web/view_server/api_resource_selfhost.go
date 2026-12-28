package view_server

import (
	"bigdevops/src/common"
	"bigdevops/src/config"
	"bigdevops/src/models"
	"fmt"
	"net"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// 手动维护的自建机。装了 Agent 的由 Agent 上报维护，这里只能下架

const (
	selfHostMaxBatch = 500       // 一次最多录入多少台
	selfHostMaxErrs  = 20        // 最多返回多少条错误
	manualIdPrefix   = "manual-" // 没有填 SN 时生成的实例 ID 前缀
)

var selfHostEnvs = []string{"", "dev", "test", "stage", "press", "prod"}

type selfHost struct {
	Id          uint     `json:"id"`
	Row         int      `json:"row"` // 导入文件里的行号，用于提示错误
	Name        string   `json:"name"`
	HostName    string   `json:"hostName"`
	Sn          string   `json:"sn"`
	PrivateIps  []string `json:"privateIps"`
	PublicIps   []string `json:"publicIps"`
	Cpu         int      `json:"cpu"`
	MemoryGb    int      `json:"memoryGb"`
	DiskGb      int      `json:"diskGb"`
	OsName      string   `json:"osName"`
	Zone        string   `json:"zone"`
	Env         string   `json:"env"`
	Description string   `json:"description"`
}

// normalize 去掉首尾空格，检查格式
func (h *selfHost) normalize() error {
	for _, f := range []struct {
		label string
		value *string
	}{{"名称", &h.Name}, {"主机名", &h.HostName}, {"SN", &h.Sn}, {"操作系统", &h.OsName}, {"机房", &h.Zone}, {"环境", &h.Env}, {"说明", &h.Description}} {
		*f.value = strings.TrimSpace(*f.value)
		if utf8.RuneCountInString(*f.value) > 100 {
			return fmt.Errorf("%s不能超过 100 个字", f.label)
		}
	}
	if h.Name == "" {
		return fmt.Errorf("名称不能为空")
	}
	if !slices.Contains(selfHostEnvs, h.Env) {
		return fmt.Errorf("环境只能是 %s", strings.Join(selfHostEnvs[1:], "、"))
	}
	for _, f := range []struct {
		label string
		value int
	}{{"CPU", h.Cpu}, {"内存", h.MemoryGb}, {"磁盘", h.DiskGb}} {
		if f.value < 0 || f.value > 1<<20 {
			return fmt.Errorf("%s的数值不正确", f.label)
		}
	}
	for _, list := range []*[]string{&h.PrivateIps, &h.PublicIps} {
		ips := []string{}
		for _, s := range *list {
			if s = strings.TrimSpace(s); s == "" {
				continue
			}
			ip := net.ParseIP(s)
			if ip == nil {
				return fmt.Errorf("IP %s 格式不正确", s)
			}
			if !slices.Contains(ips, ip.String()) {
				ips = append(ips, ip.String())
			}
		}
		*list = ips
	}
	if len(h.PrivateIps) == 0 {
		return fmt.Errorf("至少填一个内网 IP")
	}
	return nil
}

func (h *selfHost) applyTo(ecs *models.ResourceEcs) {
	ecs.InstanceName = h.Name
	ecs.HostName = h.HostName
	ecs.PrivateIpAddress = h.PrivateIps
	ecs.PublicIpAddresses = h.PublicIps
	ecs.Cpu = h.Cpu
	ecs.Memory = h.MemoryGb * 1024
	ecs.DiskIds = models.StringArray{}
	if h.DiskGb > 0 {
		ecs.DiskIds = models.StringArray{fmt.Sprintf("local(%dG)", h.DiskGb)}
	}
	ecs.OSName = h.OsName
	ecs.ZoneId = h.Zone
	ecs.Env = h.Env
	ecs.Description = h.Description
	if h.Sn != "" {
		ecs.InstanceId = h.Sn
	} else if !strings.HasPrefix(ecs.InstanceId, manualIdPrefix) {
		ecs.InstanceId = manualIdPrefix + uuid.New().String()
	}
	ecs.Hash = ecs.GenHash()
}

// hostIndex 已有主机的内网 IP 和实例 ID。Agent 靠这两项认领记录，所以不能重复
type hostIndex struct {
	ips, ids map[string]string
}

// newHostIndex exclude 是正在编辑的主机
func newHostIndex(exclude uint) (*hostIndex, error) {
	var list []*models.ResourceEcs
	err := models.Db.Select("id", "instance_id", "instance_name", "private_ip_address", "status").
		Where("id <> ?", exclude).Find(&list).Error
	if err != nil {
		return nil, fmt.Errorf("数据库错误%v", err)
	}
	x := &hostIndex{map[string]string{}, map[string]string{}}
	for _, ecs := range list {
		name := "已有主机「" + firstNonEmpty(ecs.InstanceName, ecs.InstanceId) + "」"
		x.ids[ecs.InstanceId] = name
		if ecs.Status == models.ResourceStatusOffline {
			continue // 云上已经释放，IP 可以给别的机器用
		}
		for _, ip := range ecs.PrivateIpAddress {
			x.ips[ip] = name
		}
	}
	return x, nil
}

// add 检查重复，没有重复就登记
func (x *hostIndex) add(h *selfHost, owner string) error {
	for _, ip := range h.PrivateIps {
		if used := x.ips[ip]; used != "" {
			return fmt.Errorf("内网 IP %s 和%s重复", ip, used)
		}
	}
	if used := x.ids[h.Sn]; h.Sn != "" && used != "" {
		return fmt.Errorf("SN %s 和%s重复", h.Sn, used)
	}
	for _, ip := range h.PrivateIps {
		x.ips[ip] = owner
	}
	if h.Sn != "" {
		x.ids[h.Sn] = owner
	}
	return nil
}

// createSelfHosts 录入一台或多台自建机，可以同时绑定到节点。有一台不合格就全部不录入
func createSelfHosts(c *gin.Context) {
	sc := c.MustGet(common.GIN_CTX_CONFIG_CONFIG).(*config.ServerConfig)
	var req struct {
		NodeId uint        `json:"node_id"`
		Hosts  []*selfHost `json:"hosts"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		common.FailWithMessage("请求格式不正确："+err.Error(), c)
		return
	}
	if len(req.Hosts) == 0 || len(req.Hosts) > selfHostMaxBatch {
		common.FailWithMessage(fmt.Sprintf("一次可以录入 1 到 %d 台", selfHostMaxBatch), c)
		return
	}

	var nodes []*models.StreeNode
	if req.NodeId != 0 {
		node, err := models.GetStreeNodeWithAdmins(req.NodeId)
		if err != nil {
			common.FailWithMessage(err.Error(), c)
			return
		}
		if !node.IsLeaf {
			common.FailWithMessage("只能绑定到叶子节点", c)
			return
		}
		if !streeNodeWritable(node, c) {
			return
		}
		nodes = append(nodes, node)
	}

	index, err := newHostIndex(0)
	if err != nil {
		common.FailWithMessage(err.Error(), c)
		return
	}
	var errs []string
	var list []*models.ResourceEcs
	for i, h := range req.Hosts {
		if h == nil {
			h = &selfHost{}
		}
		where := fmt.Sprintf("第 %d 行", firstPositive(h.Row, i+1))
		err := h.normalize()
		if err == nil {
			err = index.add(h, where)
		}
		if err != nil {
			if len(req.Hosts) == 1 && h.Row == 0 {
				errs = append(errs, err.Error())
			} else {
				errs = append(errs, where+"："+err.Error())
			}
			continue
		}
		ecs := &models.ResourceEcs{VmType: 2, Status: models.EcsStatusUnknown, BindNodes: nodes}
		ecs.Vendor = "self"
		h.applyTo(ecs)
		list = append(list, ecs)
	}
	if len(errs) > 0 {
		msg := strings.Join(errs[:min(len(errs), selfHostMaxErrs)], "；")
		if len(errs) > selfHostMaxErrs {
			msg += fmt.Sprintf("；还有 %d 处错误", len(errs)-selfHostMaxErrs)
		}
		common.FailWithMessage(msg, c)
		return
	}

	// 只写绑定关系，不改节点本身
	if err := models.Db.Omit("BindNodes.*").CreateInBatches(list, 100).Error; err != nil {
		sc.Logger.Error("录入自建机错误", zap.Error(err))
		common.FailWithMessage("录入失败："+err.Error(), c)
		return
	}
	common.OkWithMessage(fmt.Sprintf("已录入 %d 台", len(list)), c)
}

// updateSelfHost 修改手动录入的自建机
func updateSelfHost(c *gin.Context) {
	sc := c.MustGet(common.GIN_CTX_CONFIG_CONFIG).(*config.ServerConfig)
	var h selfHost
	if err := c.ShouldBindJSON(&h); err != nil {
		common.FailWithMessage("请求格式不正确："+err.Error(), c)
		return
	}
	ecs, err := models.GetResourceEcsById(int(h.Id))
	if err != nil {
		common.FailWithMessage(err.Error(), c)
		return
	}
	if ecs.Vendor != "self" {
		common.FailWithMessage("只能修改自建机，云主机由同步任务维护", c)
		return
	}
	if ecs.LastHeartbeatTime != nil {
		common.FailWithMessage("这台机器由 Agent 上报维护，手动修改会被覆盖", c)
		return
	}
	if !hostNodesWritable(ecs, c) {
		return
	}
	index, err := newHostIndex(ecs.ID)
	if err == nil {
		if err = h.normalize(); err == nil {
			err = index.add(&h, "")
		}
	}
	if err != nil {
		common.FailWithMessage(err.Error(), c)
		return
	}
	h.applyTo(ecs)
	ecs.BindNodes = nil // 绑定关系不在这里改
	if err := ecs.SaveById(); err != nil {
		sc.Logger.Error("修改自建机错误", zap.Uint("id", ecs.ID), zap.Error(err))
		common.FailWithMessage("保存失败："+err.Error(), c)
		return
	}
	common.OkWithMessage("已保存", c)
}

// deleteSelfHosts 下架自建机，同时解除和节点的绑定。有一台不能下架就全部不处理
func deleteSelfHosts(c *gin.Context) {
	sc := c.MustGet(common.GIN_CTX_CONFIG_CONFIG).(*config.ServerConfig)
	var req struct {
		Ids []uint `json:"ids"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		common.FailWithMessage("请求格式不正确："+err.Error(), c)
		return
	}
	if len(req.Ids) == 0 {
		common.FailWithMessage("请选择要下架的机器", c)
		return
	}
	var list []*models.ResourceEcs
	if err := models.Db.Preload("BindNodes").Where("id IN ?", req.Ids).Find(&list).Error; err != nil {
		common.FailWithMessage("数据库错误"+err.Error(), c)
		return
	}
	if len(list) == 0 {
		common.FailWithMessage("机器不存在，可能已经下架", c)
		return
	}
	var names []string
	for _, ecs := range list {
		name := firstNonEmpty(ecs.InstanceName, ecs.InstanceId)
		if ecs.Vendor != "self" {
			common.FailWithMessage(fmt.Sprintf("「%s」是云主机，请在云平台释放", name), c)
			return
		}
		if ecs.LastHeartbeatTime != nil && time.Since(*ecs.LastHeartbeatTime) <= models.AgentOfflineAfter {
			common.FailWithMessage(fmt.Sprintf("「%s」的 Agent 还在上报，下架后会重新出现，请先停掉 Agent", name), c)
			return
		}
		if !hostNodesWritable(ecs, c) {
			return
		}
		names = append(names, name)
	}
	err := models.Db.Transaction(func(tx *gorm.DB) error {
		for _, ecs := range list {
			if err := tx.Select(clause.Associations).Unscoped().Delete(ecs).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		sc.Logger.Error("下架自建机错误", zap.Error(err))
		common.FailWithMessage("下架失败："+err.Error(), c)
		return
	}
	sc.Logger.Info("下架自建机", zap.String("用户", c.GetString(common.GIN_CTX_JWT_USER_NAME)), zap.Strings("机器", names))
	common.OkWithMessage(fmt.Sprintf("已下架 %d 台", len(list)), c)
}

// hostNodesWritable 主机绑定的每个节点都要有权限，否则会影响别人的节点。不能时已写好响应
func hostNodesWritable(ecs *models.ResourceEcs, c *gin.Context) bool {
	for _, bound := range ecs.BindNodes {
		node, err := models.GetStreeNodeWithAdmins(bound.ID)
		if err != nil {
			common.FailWithMessage(err.Error(), c)
			return false
		}
		if !streeNodeWritable(node, c) {
			return false
		}
	}
	return true
}

func firstPositive(a, b int) int {
	if a > 0 {
		return a
	}
	return b
}
