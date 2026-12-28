package models

import "time"

type ResourceCommon struct {
	Hash string `json:"hash" gorm:"uniqueIndex;type:varchar(128);comment:增量更新唯一标识"`
	//InstanceId string `json:"InstanceId,omitempty" gorm:"uniqueIndex;type:varchar(100);comment:实例id"`

	Vendor string `json:"Vendor" gorm:"type:varchar(200);comment:云厂商 阿里 华为 aws"`
	//VpcId  string `json:"VpcId,omitempty" gorm:"comment:专有网络VPC ID"`
	ZoneId string `json:"ZoneId,omitempty" gorm:"comment:实例可用区"`

	AccountName string      `json:"account_name"`
	Tags        StringArray `json:"Tags" gorm:"comment:标签集合[k1=v1,k2=v2]"`
	Env         string      `json:"Env" gorm:"comment:环境标识：dev开发 |test测试 |stage预发 |press压测 | prod生产"`
}

// ResourceStatusOffline 云上已经查不到的资源，保留一段时间后才删除
const ResourceStatusOffline = "已下线"

// CloudInfo 所属的云厂商、账号和地区
func (r *ResourceCommon) CloudInfo() ResourceCommon {
	return *r
}

// offlineFields 标记下线要改的字段。hash 有唯一索引且参与变更判断，改掉后资源重新出现时会恢复成云上的数据
func offlineFields(statusColumn, uid string) map[string]interface{} {
	return map[string]interface{}{statusColumn: ResourceStatusOffline, "hash": "offline:" + uid}
}

func offlineSince(status string, updatedAt time.Time) *time.Time {
	if status != ResourceStatusOffline {
		return nil
	}
	return &updatedAt
}

// notOffline 排除已下线的资源
func notOffline(statusColumn string) string {
	return "(" + statusColumn + " IS NULL OR " + statusColumn + " <> '" + ResourceStatusOffline + "')"
}

// hashTime 参与变更判断的时间，只精确到秒，和数据库精度、时区无关
func hashTime(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}
