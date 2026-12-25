package models

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	"gorm.io/gorm/clause"
)

type ResourceDns struct {
	Model

	// 基础资产信息
	Vendor string `json:"vendor" gorm:"index"` // godaddy, dynadot
	Domain string `json:"domain" gorm:"index"` // 主域名
	Name   string `json:"name" gorm:"index"`   // 主机记录 (如 www, @)
	Type   string `json:"type" gorm:"index"`   // 记录类型 (A, CNAME, TXT)
	Value  string `json:"value"`               // 记录值 (IP 或 别名)
	TTL    int    `json:"ttl"`                 // 生存时间
	Hash   string `json:"hash" gorm:"index"`   // 用于快速判断变更的 Hash

	// 关联信息
	AssociatedInstanceId string       `json:"associated_instance_id" gorm:"index"` // 关联的 ECS/ELB ID
	EcsInstanceId        string       `json:"ecs_instance_id" gorm:"index"`        // 关联的 ECS 实例 ID (修改后) // 关联的 ECS/ELB ID
	BindNodes            []*StreeNode `json:"bind_nodes,omitempty" gorm:"many2many:resource_stree_bind_dnss;comment:绑定的服务树节点"`
}

func (r *ResourceDns) GenHash() string {
	raw := fmt.Sprintf("%s-%s-%s-%s-%d", r.Domain, r.Name, r.Type, r.Value, r.TTL)
	hash := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(hash[:])
}

// CreateOne 入库
func (r *ResourceDns) CreateOne() error {
	return Db.Create(r).Error
}

// UpdateOne 更新
func (r *ResourceDns) UpdateOne() error {
	return Db.Save(r).Error
}

// DeleteOne 删除，同时解除服务树绑定
func (r *ResourceDns) DeleteOne() error {
	return Db.Select(clause.Associations).Delete(r).Error
}

// Key 一条解析记录的唯一标识。同一名称和类型可以有多个值，所以包含记录值
func (r *ResourceDns) Key() string {
	return strings.Join([]string{r.Domain, r.Name, r.Type, r.Value}, "\x00")
}

func (r *ResourceDns) UpdateBindNodes(nodes []*StreeNode) error {
	return Db.Model(r).Association("BindNodes").Replace(nodes)
}

func GetResourceDnsById(id string) (*ResourceDns, error) {
	var res ResourceDns
	err := Db.Where("id = ?", id).Preload("BindNodes").First(&res).Error
	return &res, err
}

func GetResourceDnsAll() ([]*ResourceDns, error) {
	var list []*ResourceDns
	err := Db.Preload("BindNodes").Find(&list).Error
	return list, err
}
