package models

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
)

// 服务树的批量查询。节点关系一次读出后在内存里计算，资源按节点集合一次查出，
// 查询次数和节点数量无关

type streeTree struct {
	nodes    map[uint]*StreeNode
	children map[uint][]*StreeNode
}

// loadStreeTree 读取全部节点的父子关系，不含资源
func loadStreeTree() (*streeTree, error) {
	var nodes []*StreeNode
	if err := Db.Select("id", "pid", "title", "is_leaf").Order("id").Find(&nodes).Error; err != nil {
		return nil, fmt.Errorf("数据库错误%v", err)
	}
	t := &streeTree{nodes: map[uint]*StreeNode{}, children: map[uint][]*StreeNode{}}
	for _, node := range nodes {
		t.nodes[node.ID] = node
		t.children[node.Pid] = append(t.children[node.Pid], node)
	}
	return t, nil
}

// subtree 节点自己和所有下级节点的 ID。visited 防止父子关系成环时死循环
func (t *streeTree) subtree(id uint) []uint {
	ids := []uint{id}
	visited := map[uint]bool{id: true}
	for i := 0; i < len(ids); i++ {
		if node := t.nodes[ids[i]]; i > 0 && node.IsLeaf {
			continue
		}
		for _, child := range t.children[ids[i]] {
			if !visited[child.ID] {
				visited[child.ID] = true
				ids = append(ids, child.ID)
			}
		}
	}
	return ids
}

// path 从顶级节点开始的完整路径，关系成环时返回空
func (t *streeTree) path(id uint) string {
	var titles []string
	visited := map[uint]bool{}
	for node := t.nodes[id]; node != nil; node = t.nodes[node.Pid] {
		if visited[node.ID] {
			return ""
		}
		visited[node.ID] = true
		titles = append([]string{node.Title}, titles...)
	}
	return strings.Join(titles, ".")
}

// GetSubtreeNodeIds 节点自己和所有下级节点的 ID
func GetSubtreeNodeIds(id uint) ([]uint, error) {
	tree, err := loadStreeTree()
	if err != nil {
		return nil, err
	}
	if tree.nodes[id] == nil {
		return nil, fmt.Errorf("StreeNode不存在")
	}
	return tree.subtree(id), nil
}

// GetStreeNodeWithAdmins 只带负责人，用于权限校验
func GetStreeNodeWithAdmins(id uint) (*StreeNode, error) {
	var node StreeNode
	if err := Db.Preload("OpsAdmins").Where("id = ?", id).First(&node).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, fmt.Errorf("StreeNode不存在")
		}
		return nil, fmt.Errorf("数据库错误%v", err)
	}
	return &node, nil
}

// FillStreeNodes 批量填充节点的路径和资源统计
func FillStreeNodes(nodes []*StreeNode) error {
	if len(nodes) == 0 {
		return nil
	}
	tree, err := loadStreeTree()
	if err != nil {
		return err
	}
	subtrees := make([][]uint, len(nodes))
	needed := map[uint]bool{}
	for i, node := range nodes {
		subtrees[i] = tree.subtree(node.ID)
		for _, id := range subtrees[i] {
			needed[id] = true
		}
	}
	ids := make([]uint, 0, len(needed))
	for id := range needed {
		ids = append(ids, id)
	}

	// 只取统计要用的字段
	columns := func(names ...string) func(*gorm.DB) *gorm.DB {
		return func(db *gorm.DB) *gorm.DB { return db.Select(names) }
	}
	var loaded []*StreeNode
	err = Db.Select("id", "is_leaf").Where("id IN ?", ids).
		Preload("BindEcss", columns("id", "instance_id", "vendor", "zone_id", "os_name", "cpu", "memory", "disk_ids")).
		Preload("BindElbs", columns("id", "load_balancer_id", "vendor", "zone_id", "load_balancer_type")).
		Preload("BindRds", columns("id", "vendor", "engine")).
		Preload("BindDnss", columns("id")).
		Find(&loaded).Error
	if err != nil {
		return fmt.Errorf("数据库错误%v", err)
	}
	byId := map[uint]*StreeNode{}
	for _, node := range loaded {
		byId[node.ID] = node
	}
	dns, err := loadDnsIndex(loaded)
	if err != nil {
		return err
	}

	for i, node := range nodes {
		all := make([]*StreeNode, 0, len(subtrees[i]))
		for _, id := range subtrees[i] {
			if n := byId[id]; n != nil {
				all = append(all, n)
			}
		}
		node.Key = node.ID
		node.NodePath = tree.path(node.ID)
		node.FillFrontResource()
		node.fillEcsStats(all)
		node.fillElbStats(all)
		node.fillRdsStats(all)
		node.fillDnsStats(dns.of(all))
	}
	return nil
}

// dnsIndex 按 ID、关联的 ECS、关联的 ELB 查找域名记录
type dnsIndex struct {
	byId         map[uint]*ResourceDns
	byEcs, byElb map[string][]*ResourceDns
}

func loadDnsIndex(nodes []*StreeNode) (*dnsIndex, error) {
	index := &dnsIndex{map[uint]*ResourceDns{}, map[string][]*ResourceDns{}, map[string][]*ResourceDns{}}
	dnsIds, ecsIds, elbIds := DnsSources(nodes)
	if len(dnsIds)+len(ecsIds)+len(elbIds) == 0 {
		return index, nil
	}
	var list []*ResourceDns
	err := Db.Select("id", "vendor", "type", "ecs_instance_id", "associated_instance_id").
		Where("id IN ? OR ecs_instance_id IN ? OR associated_instance_id IN ?", dnsIds, ecsIds, elbIds).Find(&list).Error
	if err != nil {
		return nil, fmt.Errorf("数据库错误%v", err)
	}
	for _, dns := range list {
		index.byId[dns.ID] = dns
		index.byEcs[dns.EcsInstanceId] = append(index.byEcs[dns.EcsInstanceId], dns)
		index.byElb[dns.AssociatedInstanceId] = append(index.byElb[dns.AssociatedInstanceId], dns)
	}
	return index, nil
}

// of 这些节点下的域名，去重
func (x *dnsIndex) of(nodes []*StreeNode) []*ResourceDns {
	dnsIds, ecsIds, elbIds := DnsSources(nodes)
	seen := map[uint]bool{}
	var out []*ResourceDns
	add := func(list ...*ResourceDns) {
		for _, dns := range list {
			if dns != nil && !seen[dns.ID] {
				seen[dns.ID] = true
				out = append(out, dns)
			}
		}
	}
	for _, id := range dnsIds {
		add(x.byId[id])
	}
	for _, id := range ecsIds {
		add(x.byEcs[id]...)
	}
	for _, id := range elbIds {
		add(x.byElb[id]...)
	}
	return out
}

// boundTo 绑定在这些节点上的资源 ID 子查询
func boundTo(table, column string, nodeIds []uint) *gorm.DB {
	return Db.Table(table).Select(column).Where("stree_node_id IN ?", nodeIds)
}

// EcsOfNodes 这些节点绑定的主机
func EcsOfNodes(nodeIds []uint) *gorm.DB {
	return Db.Model(&ResourceEcs{}).Where("id IN (?)", boundTo("resource_stree_bind_ecss", "resource_ecs_id", nodeIds))
}

// ElbOfNodes 这些节点绑定的负载均衡
func ElbOfNodes(nodeIds []uint) *gorm.DB {
	return Db.Model(&ResourceElb{}).Where("id IN (?)", boundTo("resource_stree_bind_elbs", "resource_elb_id", nodeIds))
}

// RdsOfNodes 这些节点绑定的数据库
func RdsOfNodes(nodeIds []uint) *gorm.DB {
	return Db.Model(&ResourceRds{}).Where("id IN (?)", boundTo("resource_stree_bind_rdss", "resource_rds_id", nodeIds))
}

// DnsOfNodes 这些节点的域名，规则同 DnsSources
func DnsOfNodes(nodeIds []uint) (*gorm.DB, error) {
	var manual []uint
	if err := Db.Table("resource_stree_bind_dnss").Where("stree_node_id IN ?", nodeIds).Distinct().Pluck("stree_node_id", &manual).Error; err != nil {
		return nil, fmt.Errorf("数据库错误%v", err)
	}
	isManual := map[uint]bool{}
	for _, id := range manual {
		isManual[id] = true
	}
	var auto []uint
	for _, id := range nodeIds {
		if !isManual[id] {
			auto = append(auto, id)
		}
	}
	return Db.Model(&ResourceDns{}).Where("id IN (?) OR ecs_instance_id IN (?) OR associated_instance_id IN (?)",
		boundTo("resource_stree_bind_dnss", "resource_dns_id", manual),
		EcsOfNodes(auto).Select("instance_id").Where("instance_id <> ''"),
		ElbOfNodes(auto).Select("load_balancer_id").Where("load_balancer_id <> ''"),
	), nil
}

// EcsStatusIs 按页面上显示的状态筛选。自建机的状态由心跳决定，规则同 ResourceEcs.FillFrontAllData
func EcsStatusIs(q *gorm.DB, status string) *gorm.DB {
	status = strings.ToLower(status)
	cloud := "(vendor <> 'self' AND LOWER(status) = ?)"
	cutoff := time.Now().Add(-AgentOfflineAfter)
	switch status {
	case "running":
		return q.Where(cloud+" OR (vendor = 'self' AND last_heartbeat_time >= ?)", status, cutoff)
	case "stopped":
		return q.Where(cloud+" OR (vendor = 'self' AND last_heartbeat_time < ?)", status, cutoff)
	case strings.ToLower(EcsStatusUnknown):
		return q.Where(cloud+" OR (vendor = 'self' AND last_heartbeat_time IS NULL)", status)
	}
	return q.Where(cloud, status)
}
