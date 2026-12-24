package view_server

import (
	"bigdevops/src/common"
	"bigdevops/src/config"
	"bigdevops/src/models"
	"fmt"
	"strings"

	"github.com/gin-gonic/gin"
)

const (
	defaultRoleValue = "user"
	noRoleMsg        = "账号没有可用的角色，请联系管理员分配角色后再登录"
)

// GetLoginMethods GET /auth/methods - 返回已启用的单点登录方式，只返回开关，不含任何配置
func GetLoginMethods(c *gin.Context) {
	sc := c.MustGet(common.GIN_CTX_CONFIG_CONFIG).(*config.ServerConfig)
	common.OkWithData(gin.H{
		ssoProviderOidc:     sc.OIDC != nil && sc.OIDC.Enable,
		ssoProviderDingTalk: sc.DingTalkSSOC != nil && sc.DingTalkSSOC.Enable,
	}, c)
}

// 以下查找函数只使用能确认是同一个人的信息。
// 姓名会重复，也可能由本人修改，不能用来关联账号，否则会登录到别人的账号上。

// findUserByVerifiedEmail 按邮箱查找账号，邮箱必须已在 Keycloak 中验证
func findUserByVerifiedEmail(email string, verified bool) *models.SystemUser {
	if email == "" || !verified || strings.Contains(email, "@dingtalk.local") {
		return nil
	}
	return firstUser("email = ?", email)
}

// findUserByMobile 按手机号查找账号
func findUserByMobile(mobile string) *models.SystemUser {
	if mobile == "" {
		return nil
	}
	return firstUser("mobile = ?", mobile)
}

// findUserByDingTalk 先按钉钉 userId / unionId 查找，再按钉钉返回的手机号查找
func findUserByDingTalk(userId, unionId, mobile string) *models.SystemUser {
	var u *models.SystemUser
	switch {
	case userId != "" && unionId != "":
		u = firstUser("ding_talk_user_id = ? OR ding_talk_union_id = ?", userId, unionId)
	case userId != "":
		u = firstUser("ding_talk_user_id = ?", userId)
	case unionId != "":
		u = firstUser("ding_talk_union_id = ?", unionId)
	}
	if u != nil {
		return u
	}
	return findUserByMobile(mobile)
}

func firstUser(query string, args ...interface{}) *models.SystemUser {
	var u models.SystemUser
	if models.Db.Where(query, args...).First(&u).Error != nil {
		return nil
	}
	return &u
}

// assignDefaultRole 给没有角色的账号分配普通用户角色。
// 找不到该角色时返回错误，绝不能改用其他角色，否则可能把管理员权限给出去。
func assignDefaultRole(user *models.SystemUser) (*models.SystemUser, error) {
	role, err := models.GetRoleByRoleValue(defaultRoleValue)
	if err != nil {
		return nil, fmt.Errorf("查找默认角色 %s 失败: %w", defaultRoleValue, err)
	}
	return assignRoles(user, []*models.SystemRole{role})
}

func assignRoles(user *models.SystemUser, roles []*models.SystemRole) (*models.SystemUser, error) {
	if err := user.UpdateOne(roles); err != nil {
		return nil, fmt.Errorf("分配角色失败: %w", err)
	}
	return models.GetUserByUsername(user.Username)
}
