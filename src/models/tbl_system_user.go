package models

import (
	"bigdevops/src/common"
	"errors"
	"fmt"
	"strings"
	"sync"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// SystemUser 基于前端依赖的user 字段
type SystemUser struct {
	Model
	// UserId      int    `json:"userId,omitempty" gorm:"comment:用户id"`
	Username    string `json:"userName" gorm:"type:varchar(100);uniqueIndex;comment:用户登录名"`
	Password    string `json:"-" gorm:"comment:用户登录密码"`
	ReqPassword string `json:"password,omitempty" gorm:"-"` //仅用于接收前端 JSON 中的 password 传参，不涉及数据库存取

	Email  string `json:"email,omitempty" gorm:"comment:用户邮箱"`
	Mobile string `json:"mobile,omitempty" gorm:"type:varchar(20);comment:用户手机号"`

	RealName           string                          `json:"realName,omitempty" gorm:"comment:用户昵称"`
	Avatar             string                          `json:"avatar,omitempty" gorm:"type:varchar(500);comment:用户头像URL"`
	Desc               string                          `json:"desc,omitempty" gorm:"comment:用户描述"`
	FeiShuUserId       string                          `json:"feiShuUserId,omitempty" gorm:"comment:飞书userid"`
	DingTalkUserId     string                          `json:"dingTalkUserId,omitempty" gorm:"type:varchar(100);index;comment:钉钉员工userid/工号"`
	DingTalkUnionId    string                          `json:"dingTalkUnionId,omitempty" gorm:"type:varchar(100);index;comment:钉钉全局唯一unionid"`
	HomePath           string                          `json:"homePath,omitempty" gorm:"comment:登录后跳转地址"`
	Enable             int                             `json:"enable,omitempty" gorm:"default:1;comment:用户是否被冻结 1正常 2冻结"`
	Roles              []*SystemRole                   `json:"roles,omitempty" gorm:"many2many:system_user_roles"`
	OpsNodes           []*StreeNode                    `json:"ops_nodes,omitempty" gorm:"many2many:resource_stree_ops_admins;comment:人员服务树节点"`
	StaticReceiveUsers []*MonitorAlertManagerSendGroup `json:"staticReceiveUsers,omitempty" gorm:"many2many:monitor_alert_static_receive_users;comment:人员告警组节点"`
	FirstUpgradeUsers  []*MonitorAlertManagerSendGroup `json:"firstUpgradeUsers,omitempty" gorm:"many2many:monitor_alert_first_upgrade_users;comment:人员第一告警组节点"`
	MonitorOnDutyGroup []*MonitorOndutyGroup           `json:"monitorOnDutyGroup,omitempty" gorm:"many2many:monitor_onduty_users;comment:值班人列表"`

	Processes   []WorkOrderProcess    `json:"-" gorm:"foreignKey:UserID"`
	FormDesigns []WorkOrderFormDesign `json:"-" gorm:"foreignKey:UserID"`

	RolesFront []string `json:"rolesFront,omitempty" gorm:"-"`
}

// UserCreateRequest 新增用户专用的请求结构体
type UserCreateRequest struct {
	Username   string   `json:"userName" binding:"required"`
	Password   string   `json:"password" binding:"required"` // 这里正常接收密码
	RealName   string   `json:"realName"`
	Desc       string   `json:"desc"`
	RolesFront []string `json:"rolesFront"`
}

// GetLoginUser 按用户名查找要登录的账号，账号不存在时返回 nil, nil
func GetLoginUser(username string) (*SystemUser, error) {
	var dbUser SystemUser
	err := Db.Where("username = ? ", username).Preload("Roles").First(&dbUser).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("数据库错误: %w", err)
	}
	return &dbUser, nil
}

// 账号不存在时用来比对的哈希，让响应时间与账号存在时一致
var dummyPasswordHash = sync.OnceValue(func() string { return common.BcryptHash("dummy") })

// CheckLoginPassword 校验密码，user 为 nil 时同样耗时并返回 false
func CheckLoginPassword(user *SystemUser, password string) bool {
	if user == nil || user.Password == "" {
		common.BcryptCheck(password, dummyPasswordHash())
		return false
	}
	return common.BcryptCheck(password, user.Password)
}

func GetUserByUsername(userName string) (*SystemUser, error) {
	var dbUser SystemUser
	err := Db.Where("username = ? ", userName).Preload("Roles").Preload("Roles.Menus").First(&dbUser).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, fmt.Errorf("用户名不存在")
		}
		return nil, fmt.Errorf("数据库错误%v", err)
	}
	return &dbUser, nil
}

func (obj *SystemUser) CreateOne() error {
	return Db.Create(obj).Error
}

func (obj *SystemUser) UpdateOne(roles []*SystemRole) error {
	// 使用事务确保两步操作“同生共死”
	return Db.Transaction(func(tx *gorm.DB) error {
		// 1. 更新用户表基本字段
		// 使用 Omit("password") 确保不小心传空的密码不会覆盖数据库原密码
		db := tx.Model(obj).Where("id = ?", obj.ID)
		if obj.Password == "" {
			db = db.Omit("password")
		}

		if err := db.Updates(obj).Error; err != nil {
			return err // 返回错误，事务会自动回滚
		}

		// 2. 更新多对多关联 (中间表)
		// Replace 会自动计算差异并同步 system_user_roles 表
		if err := tx.Model(obj).Association("Roles").Replace(roles); err != nil {
			return err
		}

		return nil // 返回 nil，事务会自动提交
	})
}

func GetUserAll() (users []*SystemUser, err error) {
	err = Db.Preload("Roles").Find(&users).Error
	return
}

func GetUserListWithFilter(userName, realName string) (users []*SystemUser, err error) {
	query := Db.Model(&SystemUser{}).Preload("Roles")
	if userName = strings.TrimSpace(userName); userName != "" {
		query = query.Where("username LIKE ?", "%"+userName+"%")
	}
	if realName = strings.TrimSpace(realName); realName != "" {
		query = query.Where("real_name LIKE ?", "%"+realName+"%")
	}
	err = query.Order("id asc").Find(&users).Error
	return
}

func GetUserById(id int) (*SystemUser, error) {
	var dbUser SystemUser
	err := Db.Where("id = ? ", id).Preload("Roles").First(&dbUser).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, fmt.Errorf("用户不存在")
		}
		return nil, fmt.Errorf("数据库错误%v", err)
	}
	return &dbUser, nil
}

func GetUserByName(name string) (*SystemUser, error) {
	var dbUser SystemUser
	err := Db.Where("username = ? ", name).Preload("Roles").First(&dbUser).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, fmt.Errorf("用户不存在")
		}
		return nil, fmt.Errorf("数据库错误%v", err)
	}
	return &dbUser, nil
}

func (obj *SystemUser) DeleteOne() error {
	return Db.Select(clause.Associations).Unscoped().Delete(obj).Error
}

func (obj *SystemUser) UpdateEnable() error {
	return Db.Model(obj).Select("Enable").Updates(obj).Error
}
