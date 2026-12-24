package models

import (
	"bigdevops/src/common"
	"fmt"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type SystemRole struct {
	Model
	OrderNo   int           `json:"orderNo,omitempty" gorm:"comment:排序"`
	RoleName  string        `json:"roleName,omitempty" gorm:"type:varchar(100);uniqueIndex;comment:角色中文名称"`
	RoleValue string        `json:"roleValue,omitempty" gorm:"type:varchar(100);uniqueIndex;comment:角色值"`
	Remark    string        `json:"remark,omitempty" gorm:"comment:用户描述"`
	Status    string        `json:"status,omitempty" gorm:"default:1;comment:角色是否开启 1正常 2冻结"`
	Users     []*SystemUser `json:"users,omitempty" gorm:"many2many:system_user_roles"`
	Menus     []*SystemMenu `json:"menus,omitempty" gorm:"many2many:system_role_menus"`
	Apis      []*SystemApi  `json:"apis,omitempty" gorm:"many2many:system_role_apis"`
	MenuIds   []int         `json:"menuIds,omitempty" gorm:"-"`
	ApiIds    []int         `json:"apiIds,omitempty" gorm:"-"`
}

// ActiveRoles 用户当前生效的角色，停用的角色不带来任何权限
func (obj *SystemUser) ActiveRoles() []*SystemRole {
	roles := make([]*SystemRole, 0, len(obj.Roles))
	for _, role := range obj.Roles {
		if role != nil && role.Status != common.COMMON_STATUS_DISABLE {
			roles = append(roles, role)
		}
	}
	return roles
}

// SyncRolePolicies 把角色的接口权限写进 casbin，oldRoleValue 是改名前的角色值
func SyncRolePolicies(oldRoleValue, roleValue string, apis []*SystemApi) error {
	for _, value := range []string{oldRoleValue, roleValue} {
		if value == "" {
			continue
		}
		if _, err := CasbinEnforcer.RemoveFilteredPolicy(0, value); err != nil {
			return err
		}
	}
	// 重复的规则会让整批添加失败，先去重
	seen := map[string]bool{}
	var rules [][]string
	for _, api := range apis {
		if key := api.Method + " " + api.Path; api.Path != "" && !seen[key] {
			seen[key] = true
			rules = append(rules, []string{roleValue, api.Path, api.Method})
		}
	}
	if len(rules) == 0 {
		return nil
	}
	ok, err := CasbinEnforcer.AddPolicies(rules)
	if err == nil && !ok {
		err = fmt.Errorf("权限规则没有写入")
	}
	return err
}

func GetRoleAll() (roles []*SystemRole, err error) {
	err = Db.Preload("Apis").Preload("Menus").Preload("Users").Find(&roles).Error
	return
}

func GetRoleByRoleValue(roleValue string) (*SystemRole, error) {
	var dbRole SystemRole
	err := Db.Where("role_value = ?", roleValue).Preload("Apis").Preload("Menus").First(&dbRole).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, fmt.Errorf("角色不存在：%w", err)
		}
		return nil, fmt.Errorf("数据库错误：%w", err)
	}
	return &dbRole, nil
}

func (obj *SystemRole) CreateOne() error {
	return Db.Create(obj).Error
}

func GetRoleById(id int) (*SystemRole, error) {
	var dbRole SystemRole
	err := Db.Where("id = ? ", id).Preload("Menus").First(&dbRole).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, fmt.Errorf("角色不存在")
		}
		return nil, fmt.Errorf("数据库错误%v", err)
	}
	return &dbRole, nil
}

func (obj *SystemRole) UpdateMenus(menus []*SystemMenu) error {
	return Db.Transaction(func(tx *gorm.DB) error {
		// 1. 更新角色基本信息
		if err := tx.Model(obj).Updates(obj).Error; err != nil {
			return err
		}
		// 2. 更新中间表
		return tx.Model(obj).Association("Menus").Replace(menus)
	})
}

func (obj *SystemRole) UpdateApis(apis []*SystemApi) error {
	return Db.Transaction(func(tx *gorm.DB) error {
		// 1. 更新角色基本信息
		if err := tx.Model(obj).Updates(obj).Error; err != nil {
			return err
		}
		// 2. 更新中间表
		return tx.Model(obj).Association("Apis").Replace(apis)
	})
}

func (obj *SystemRole) UpdateUsers(users []*SystemUser) error {
	return Db.Transaction(func(tx *gorm.DB) error {
		return tx.Model(obj).Association("Users").Replace(users)
	})
}

func (obj *SystemRole) DeleteOne() error {
	return Db.Select(clause.Associations).Unscoped().Delete(obj).Error
}
