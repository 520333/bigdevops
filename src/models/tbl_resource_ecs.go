package models

import (
	"bigdevops/src/common"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ResourceEcs 参考阿里云ecs表结构
type ResourceEcs struct {
	Model
	ResourceCommon
	// 核心字段
	InstanceId string `json:"InstanceId,omitempty" gorm:"uniqueIndex;type:varchar(100);comment:实例id"`
	//InstanceName string `json:"InstanceName,omitempty" gorm:"uniqueIndex;type:varchar(100);comment:实例名称，支持通配符*进行模糊搜索"`
	InstanceName string `json:"title,omitempty" gorm:"type:varchar(100);comment:实例名称，支持通配符*进行模糊搜索"`
	InstanceType string `json:"InstanceType,omitempty" gorm:"comment:实例规格"`

	// 绑定的叶子节点 多对多
	BindNodes []*StreeNode `json:"bind_nodes,omitempty" gorm:"many2many:resource_stree_bind_ecss;"`
	// 常见字段
	VpcId  string `json:"VpcId,omitempty" gorm:"comment:专有网络VPC ID"`
	VmType int    `json:"VmType" gorm:"default:1;comment:资源种类: 1=云虚拟机, 2=物理机, 3=容器"`
	OSType string `json:"OSType,omitempty" gorm:"comment:操作系统类型"`
	//ZoneId      string `json:"ZoneId,omitempty" gorm:"comment:实例可用区"`
	Status      string `json:"Status,omitempty" gorm:"comment:实例状态。取值范围：Pending创建中| Running运行中 |Starting启动中 |Stopping停止中|Stopped已停止。"`
	Cpu         int    `json:"Cpu,omitempty" gorm:"comment:vCPU数"`
	Memory      int    `json:"Memory,omitempty" gorm:"comment:内存大小 单位为MiB"`
	OSName      string `json:"OSName,omitempty" gorm:"comment:实例操作系统名称"`
	Description string `json:"Description,omitempty" gorm:"comment:实例操作系统名称"`
	ImageId     string `json:"ImageId,omitempty" gorm:"comment:镜像模板"`
	HostName    string `json:"HostName,omitempty" gorm:"type:varchar(100);comment:主机名"`
	Key         string `json:"key" gorm:"-"`
	Label       string `json:"label" gorm:"-"`
	Value       string `json:"value" gorm:"-"`

	// 字符串数组类型
	SecurityGroupIds  StringArray `json:"SecurityGroupIds,omitempty" gorm:"comment:安全组id"`
	PrivateIpAddress  StringArray `json:"PrivateIpAddress,omitempty" gorm:"comment:私有 IP 地址列表：[172.17.**.**]"`
	PublicIpAddresses StringArray `json:"PublicIpAddresses,omitempty" gorm:"comment:公网 IP 地址列表：[1.1.1.1]"`
	NetworkInterfaces StringArray `json:"NetworkInterfaces,omitempty" gorm:"comment:弹性网卡id集合[cni-xx1,cni-xx2]"`
	DiskIds           StringArray `json:"DiskIds,omitempty" gorm:"comment:云硬盘或本地盘id"`

	// 时间字段
	StartTime       *time.Time `json:"StartTime,omitempty" gorm:"comment:实例最近一次的启动时间。以 ISO 8601 为标准，并使用 UTC+0 时间，格式为 yyyy-MM-ddTHH:mmZ"`
	CreationTime    *time.Time `json:"CreationTime,omitempty" gorm:"comment:实例创建时间。以 ISO 8601 为标准，并使用 UTC+0 时间，格式为 yyyy-MM-ddTHH:mmZ"`
	ExpiredTime     *time.Time `json:"ExpiredTime,omitempty" gorm:"comment:过期时间。以 ISO 8601 为标准，并使用 UTC+0 时间，格式为 yyyy-MM-ddTHH:mmZ"`
	AutoReleaseTime *time.Time `json:"AutoReleaseTime,omitempty"`
	//LastInvokedTime *time.Time `json:"LastInvokedTime,omitempty"`
	LastHeartbeatTime *time.Time `json:"lastHeartbeatTime,omitempty" gorm:"comment:Agent最近一次心跳时间"`
}
type EcsBuyWorkOrder struct {
	Vendor       string `json:"vendor"`
	Num          int    `json:"num"`
	BindNode     string `json:"bindNode"`
	InstanceType string `json:"instance_type"`
	HostNames    string `json:"hostnames"`
}

func (obj *ResourceEcs) GenHash() string {
	h := md5.New()
	hashStr := fmt.Sprintf("%d_%d_%s_%s_%s_%s_%s_%s_%s_%s_%s_%s",
		obj.Cpu,
		obj.Memory,
		obj.Status,
		obj.InstanceName,
		obj.InstanceType,
		obj.AccountName,
		fmt.Sprintf("%v", obj.PublicIpAddresses), // 加上公网IP
		fmt.Sprintf("%v", obj.PrivateIpAddress),  // 加上内网IP
		fmt.Sprintf("%v", obj.NetworkInterfaces),
		fmt.Sprintf("%v", obj.DiskIds),
		fmt.Sprintf("%v", obj.Tags),
		hashTime(obj.ExpiredTime),
	)
	h.Write([]byte(hashStr))
	//h.Write([]byte(strconv.Itoa(rh.Cpu)))
	//h.Write([]byte(strconv.Itoa(rh.Memory)))
	return hex.EncodeToString(h.Sum(nil))

}

func (obj *ResourceEcs) Create() error {
	return Db.Create(obj).Error
}

func (obj *ResourceEcs) DeleteOne() error {
	return Db.Select(clause.Associations).Unscoped().Delete(obj).Error
}

func (obj *ResourceEcs) CreateOne() error {
	return Db.Create(obj).Error
}

func (obj *ResourceEcs) UpdateOne() error {
	omit := []string{"id", "created_at"}
	if obj.LastHeartbeatTime == nil {
		omit = append(omit, "last_heartbeat_time") // 云同步的数据没有心跳，保留 Agent 上报的
	}
	return Db.Select("*").
		Omit(omit...).
		Where("instance_id = ?", obj.InstanceId).
		Updates(obj).Error

}

// SaveById 按主键更新，用于 instance_id 本身有变化的情况
func (obj *ResourceEcs) SaveById() error {
	return Db.Model(&ResourceEcs{}).
		Where("id = ?", obj.ID).
		Select("*").
		Omit("id", "created_at").
		Updates(obj).Error
}

func (obj *ResourceEcs) UpdateBindNodes(nodes []*StreeNode) error {
	return Db.Model(obj).Association("BindNodes").Replace(nodes)
	//return Db.Where("id = ?", obj.ID).Updates(obj).Error

}

func GetResourceEcsAll() (re []*ResourceEcs, err error) {
	err = Db.Preload("BindNodes").Find(&re).Error
	return
}

func GetResourceEcsByIdsWithLimitOffset(ids []int, limit, offset int) (objs []*ResourceEcs, err error) {
	err = Db.Where("id in ?", ids).Limit(limit).Offset(offset).Find(&objs).Error
	if err == nil {
		for _, obj := range objs {
			obj.FillFrontAllData()
		}
	}
	return
}

func UpdateEcsHeartbeatByIp(ip string) error {
	if ip == "" {
		return nil
	}
	now := time.Now()
	return Db.Model(&ResourceEcs{}).
		Where("vendor = ?", "self").Where(whereIP(ip, "private_ip_address")).
		Updates(map[string]interface{}{
			"last_heartbeat_time": &now,
			"status":              "Running",
		}).Error
}

func GetResourceEcsById(id int) (*ResourceEcs, error) {
	var dbResourceEcs ResourceEcs
	err := Db.Where("id = ? ", id).Preload("BindNodes").First(&dbResourceEcs).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, fmt.Errorf("ResourceEcs不存在")
		}
		return nil, fmt.Errorf("数据库错误%v", err)
	}
	return &dbResourceEcs, nil
}

func GetResourceEcsByInstanceId(instanceId string) (*ResourceEcs, error) {
	var dbResourceEcs ResourceEcs
	err := Db.Where("instance_id = ? ", instanceId).Preload("BindNodes").First(&dbResourceEcs).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, fmt.Errorf(common.ERR_ECS_NOT_FOUND)
		}
		return nil, fmt.Errorf("数据库错误%v", err)
	}
	return &dbResourceEcs, nil
}

func GetResourceEcsUidAndHash() (map[string]string, error) {
	var objs []*ResourceEcs
	err := Db.Where("vm_type = 1").Find(&objs).Error
	if err != nil {
		return nil, err
	}
	m := make(map[string]string)
	for _, h := range objs {
		m[h.InstanceId] = h.Hash
	}
	return m, nil

}

func GetResourceEcsByIp(ip string) (*ResourceEcs, error) {
	var ecs ResourceEcs
	err := Db.Where(whereIP(ip, "public_ip_addresses", "private_ip_address")).Where(notOffline("status")).First(&ecs).Error
	if err != nil {
		return nil, err
	}
	return &ecs, nil
}

// GetResourceEcsBySnOrIP 多维度查询：先匹配 SN(InstanceId)，如果没有再匹配 IP
func GetResourceEcsBySnOrIP(sn string, ip string) (*ResourceEcs, error) {
	var ecs ResourceEcs

	// 1. 优先使用 sn (InstanceId) 精确查找
	if sn != "" {
		if err := Db.Where("instance_id = ?", sn).First(&ecs).Error; err == nil {
			return &ecs, nil
		}
	}

	// 2. 如果 sn 未命中且 ip 不为空，按内网IP/公网IP检索 (防空IP误匹配)
	if ip != "" {
		// IP 可能已经分给新机器，优先取没有下线的
		err := Db.Where(whereIP(ip, "private_ip_address", "public_ip_addresses")).
			Order("CASE WHEN status = '" + ResourceStatusOffline + "' THEN 1 ELSE 0 END").
			First(&ecs).Error
		if err == nil {
			return &ecs, nil
		}
		return nil, err
	}

	return nil, gorm.ErrRecordNotFound
}

// AgentOfflineAfter 超过这个时间没有心跳就算离线。Agent 每 5 分钟上报一次，多留 1 分钟
const AgentOfflineAfter = 6 * time.Minute

// EcsStatusUnknown 手动录入、没有装 Agent 的自建机，不知道是否在线
const EcsStatusUnknown = "Unknown"

func (obj *ResourceEcs) FillFrontAllData() {
	// 针对自建/Agent上报机器(vendor == "self")动态计算实时在线/离线状态
	// Agent端上报频率为 300 秒(5分钟)，给予定时缓冲 60 秒(共360秒/6分钟)，超过 6 分钟未收到心跳则判定为已停止/离线
	if obj.Vendor == "self" {
		if obj.LastHeartbeatTime != nil && time.Since(*obj.LastHeartbeatTime) <= AgentOfflineAfter {
			obj.Status = "Running"
		} else if obj.LastHeartbeatTime == nil {
			obj.Status = EcsStatusUnknown
		} else {
			obj.Status = "Stopped"
		}
	}

	obj.Key = fmt.Sprintf("%d", obj.ID)

	ip := ""
	if len(obj.PrivateIpAddress) > 0 {
		ip = obj.PrivateIpAddress[0]
	} else if len(obj.PublicIpAddresses) > 0 {
		ip = obj.PublicIpAddresses[0]
	}

	hostName := obj.HostName
	if hostName == "" {
		hostName = obj.InstanceName
	}

	if hostName != "" && ip != "" {
		obj.Label = fmt.Sprintf("%s(%s)", hostName, ip)
	} else if hostName != "" {
		obj.Label = hostName
	} else {
		obj.Label = ip
	}

	obj.Value = ip
	if obj.Value == "" {
		obj.Value = hostName
	}
}

func (obj *ResourceEcs) OfflineSince() *time.Time {
	return offlineSince(obj.Status, obj.UpdatedAt)
}

func (obj *ResourceEcs) MarkOffline() error {
	return Db.Model(&ResourceEcs{}).Where("id = ?", obj.ID).Updates(offlineFields("status", obj.InstanceId)).Error
}
