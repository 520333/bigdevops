package view_server

import (
	"bigdevops/src/common"
	"bigdevops/src/config"
	"bigdevops/src/models"
	"strings"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
	"gorm.io/gorm"
)

// resourceSearchLimit 每类资源最多返回多少条
const resourceSearchLimit = 20

// 关键字匹配的字段
var (
	ecsKeywordColumns = []string{"instance_name", "host_name", "instance_id", "private_ip_address", "public_ip_addresses"}
	elbKeywordColumns = []string{"load_balancer_name", "load_balancer_id", "dns_name", "public_ip_addresses"}
	rdsKeywordColumns = []string{"name", "db_instance_id", "host"}
)

// resourceHit 全局搜索的一条结果。Keyword 用于在节点的资源列表里定位到它
type resourceHit struct {
	Type    string `json:"type"`
	Name    string `json:"name"`
	Detail  string `json:"detail"`
	Keyword string `json:"keyword"`
	NodeIds []uint `json:"nodeIds"`
}

func nodeIds(nodes []*models.StreeNode) []uint {
	ids := make([]uint, 0, len(nodes))
	for _, n := range nodes {
		ids = append(ids, n.ID)
	}
	return ids
}

// likeAny 任一字段包含关键字。关键字里的 % 和 _ 按普通字符处理
func likeAny(keyword string, columns ...string) *gorm.DB {
	pattern := "%" + escapeLike(keyword) + "%"
	q := models.Db.Where("1 = 0")
	for _, col := range columns {
		q = q.Or(col+" LIKE ? ESCAPE '!'", pattern)
	}
	return q
}

// dnsKeyword 主机记录和主域名分两列存，搜完整域名时在每个点的位置拆开匹配
func dnsKeyword(keyword string) *gorm.DB {
	q := likeAny(keyword, "domain", "name", "value")
	for i, r := range keyword {
		if r == '.' {
			q = q.Or("name LIKE ? ESCAPE '!' AND domain LIKE ? ESCAPE '!'", "%"+escapeLike(keyword[:i]), escapeLike(keyword[i+1:])+"%")
		}
	}
	return q
}

func escapeLike(s string) string {
	return strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(s)
}

// searchResources 在所有资源里搜索，返回资源所在的节点
func searchResources(keyword string, c *gin.Context) {
	sc := c.MustGet(common.GIN_CTX_CONFIG_CONFIG).(*config.ServerConfig)
	hits, err := findResources(keyword)
	if err != nil {
		sc.Logger.Error("搜索资源失败", zap.String("keyword", keyword), zap.Error(err))
		common.FailWithMessage("搜索资源失败："+err.Error(), c)
		return
	}
	common.OkWithDetailed(ResponseResourceCommon{Total: len(hits), Items: hits}, "ok", c)
}

func findResources(keyword string) ([]resourceHit, error) {
	hits := []resourceHit{}
	find := func(where *gorm.DB, dest interface{}) error {
		return models.Db.Where(where).Preload("BindNodes").Order("id").Limit(resourceSearchLimit).Find(dest).Error
	}

	var ecsList []*models.ResourceEcs
	if err := find(likeAny(keyword, ecsKeywordColumns...), &ecsList); err != nil {
		return nil, err
	}
	for _, o := range ecsList {
		ips := append(append([]string{}, o.PrivateIpAddress...), o.PublicIpAddresses...)
		hits = append(hits, resourceHit{common.RESOURCE_TYPE_ECS, firstNonEmpty(o.InstanceName, o.HostName, o.InstanceId), joinNonEmpty(ips), o.InstanceId, nodeIds(o.BindNodes)})
	}

	var elbList []*models.ResourceElb
	if err := find(likeAny(keyword, elbKeywordColumns...), &elbList); err != nil {
		return nil, err
	}
	for _, o := range elbList {
		hits = append(hits, resourceHit{common.RESOURCE_TYPE_ELB, firstNonEmpty(o.LoadBalancerName, o.LoadBalancerId), firstNonEmpty(joinNonEmpty(o.PublicIpAddresses), o.DNSName), o.LoadBalancerId, nodeIds(o.BindNodes)})
	}

	var rdsList []*models.ResourceRds
	if err := find(likeAny(keyword, rdsKeywordColumns...), &rdsList); err != nil {
		return nil, err
	}
	for _, o := range rdsList {
		hits = append(hits, resourceHit{common.RESOURCE_TYPE_RDS, firstNonEmpty(o.Name, o.DBInstanceId), o.Host, o.DBInstanceId, nodeIds(o.BindNodes)})
	}

	var dnsList []*models.ResourceDns
	if err := find(dnsKeyword(keyword), &dnsList); err != nil {
		return nil, err
	}
	for _, o := range dnsList {
		ids, err := dnsNodeIds(o)
		if err != nil {
			return nil, err
		}
		name, kw := o.Name+"."+o.Domain, o.Name
		if o.Name == "@" || o.Name == "" {
			name, kw = o.Domain, o.Domain
		}
		hits = append(hits, resourceHit{common.RESOURCE_TYPE_DNS, name, o.Type + " " + o.Value, kw, ids})
	}
	return hits, nil
}

// dnsNodeIds 域名会出现在哪些节点：手动绑定的节点，加上通过 ECS/ELB 自动关联、且自己没有手动绑定过域名的节点
func dnsNodeIds(dns *models.ResourceDns) ([]uint, error) {
	ids := nodeIds(dns.BindNodes)
	seen := map[uint]bool{}
	for _, id := range ids {
		seen[id] = true
	}
	var nodes []*models.StreeNode
	addNodes := func(assets []*models.StreeNode) {
		for _, n := range assets {
			if !seen[n.ID] {
				seen[n.ID] = true
				nodes = append(nodes, n)
			}
		}
	}
	if dns.EcsInstanceId != "" {
		var ecs []*models.ResourceEcs
		if err := models.Db.Where("instance_id = ?", dns.EcsInstanceId).Preload("BindNodes").Find(&ecs).Error; err != nil {
			return nil, err
		}
		for _, o := range ecs {
			addNodes(o.BindNodes)
		}
	}
	if dns.AssociatedInstanceId != "" {
		var elb []*models.ResourceElb
		if err := models.Db.Where("load_balancer_id = ?", dns.AssociatedInstanceId).Preload("BindNodes").Find(&elb).Error; err != nil {
			return nil, err
		}
		for _, o := range elb {
			addNodes(o.BindNodes)
		}
	}
	for _, n := range nodes {
		if models.Db.Model(n).Association("BindDnss").Count() == 0 {
			ids = append(ids, n.ID)
		}
	}
	return ids, nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func joinNonEmpty(values []string) string {
	var out []string
	for _, v := range values {
		if v != "" {
			out = append(out, v)
		}
	}
	return strings.Join(out, ", ")
}
