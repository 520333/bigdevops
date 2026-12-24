package view_server

import (
	"bigdevops/src/common"
	"bigdevops/src/config"
	"bigdevops/src/models"
	"bigdevops/src/web/middleware"
	"context"
	"fmt"
	"strings"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
	"golang.org/x/oauth2"
)

type OidcCallbackReq struct {
	Code  string `json:"code" binding:"required"`
	State string `json:"state"`
}

// GetOidcLoginUrl GET /api/auth/oidc/login - 获取 Keycloak 登录跳转地址
func GetOidcLoginUrl(c *gin.Context) {
	sc := c.MustGet(common.GIN_CTX_CONFIG_CONFIG).(*config.ServerConfig)
	if sc.OIDC == nil || !sc.OIDC.Enable {
		common.ReqBadFailWithMessage("OIDC 登录未开启", c)
		return
	}
	provider, err := oidc.NewProvider(context.Background(), sc.OIDC.Issuer)
	if err != nil {
		common.ReqBadFailWithMessage(fmt.Sprintf("初始化 OIDC Provider 失败: %v", err), c)
		return
	}
	oauth2Config := oauth2.Config{
		ClientID:     sc.OIDC.ClientID,
		ClientSecret: sc.OIDC.ClientSecret,
		Endpoint:     provider.Endpoint(),
		RedirectURL:  sc.OIDC.RedirectURL,
		Scopes:       []string{oidc.ScopeOpenID, "profile", "email"},
	}
	state, err := newSsoState(c, ssoProviderOidc)
	if err != nil {
		common.ReqBadFailWithMessage("生成登录状态失败", c)
		return
	}
	authUrl := oauth2Config.AuthCodeURL(state)
	common.OkWithData(gin.H{"url": authUrl}, c)
}

// OidcCallback POST /api/auth/oidc/callback - 接收 Authorization Code 并换取 Token & 完成平台登录
func OidcCallback(c *gin.Context) {
	var req OidcCallbackReq
	if err := c.ShouldBindJSON(&req); err != nil {
		common.FailWithMessage("参数错误", c)
		return
	}
	sc := c.MustGet(common.GIN_CTX_CONFIG_CONFIG).(*config.ServerConfig)
	if sc.OIDC == nil || !sc.OIDC.Enable {
		common.ReqBadFailWithMessage("OIDC 登录未开启", c)
		return
	}
	if !checkSsoState(c, ssoProviderOidc, req.State) {
		models.RecordLoginLog(c, "", "", "OIDC单点", 0, "state 校验失败")
		common.ReqBadFailWithMessage(ssoStateInvalidMsg, c)
		return
	}
	ctx := context.Background()
	provider, err := oidc.NewProvider(ctx, sc.OIDC.Issuer)
	if err != nil {
		common.ReqBadFailWithMessage(fmt.Sprintf("OIDC Provider 错误: %v", err), c)
		return
	}
	oauth2Config := oauth2.Config{
		ClientID:     sc.OIDC.ClientID,
		ClientSecret: sc.OIDC.ClientSecret,
		Endpoint:     provider.Endpoint(),
		RedirectURL:  sc.OIDC.RedirectURL,
	}
	// 1. 使用 code 向 Keycloak 换 Token
	oauth2Token, err := oauth2Config.Exchange(ctx, req.Code)
	if err != nil {
		common.ReqBadFailWithMessage(fmt.Sprintf("交换 Token 失败: %v", err), c)
		return
	}
	// 2. 提取并校验 ID Token
	rawIDToken, ok := oauth2Token.Extra("id_token").(string)
	if !ok {
		common.ReqBadFailWithMessage("返回数据中未包含 id_token", c)
		return
	}
	verifier := provider.Verifier(&oidc.Config{ClientID: sc.OIDC.ClientID})
	idToken, err := verifier.Verify(context.Background(), rawIDToken)
	if err != nil {
		models.RecordLoginLog(c, "", "", "OIDC单点", 0, fmt.Sprintf("校验 ID Token 失败: %v", err))
		common.ReqBadFailWithMessage(fmt.Sprintf("校验 ID Token 失败: %v", err), c)
		return
	}
	// 3. 解析用户 Claim 信息 (包含 Keycloak 传过来的 groups 字段及自定义显示名 zh_name)
	var claims struct {
		PreferredUsername string   `json:"preferred_username"`
		Email             string   `json:"email"`
		EmailVerified     bool     `json:"email_verified"`
		Name              string   `json:"name"`
		ZhName            string   `json:"zh_name"`
		DisplayName       string   `json:"displayName"`
		Groups            []string `json:"groups"` // Keycloak 分配的组/角色
		RealmAccess       struct {
			Roles []string `json:"roles"`
		} `json:"realm_access"`
	}
	if err := idToken.Claims(&claims); err != nil {
		common.ReqBadFailWithMessage("解析 User Claims 失败", c)
		return
	}
	username := claims.PreferredUsername
	if username == "" {
		username = claims.Email
	}
	if username == "" {
		common.ReqBadFailWithMessage("Keycloak 未返回用户名", c)
		return
	}
	realName := strings.TrimSpace(claims.ZhName)
	if realName == "" {
		realName = strings.TrimSpace(claims.DisplayName)
	}
	if realName == "" {
		realName = strings.TrimSpace(claims.Name)
	}
	// 4. 自动开户/同步本地用户表 tbl_system_user
	dbUser, err := models.GetUserByUsername(username)
	if err != nil {
		// 4.1 检查是否该员工此前曾通过钉钉直接登录过 (避免同一个人先登钉钉再登Keycloak产生两个号)
		// 只按已验证的邮箱匹配，不按姓名匹配
		candidateUser := findUserByVerifiedEmail(claims.Email, claims.EmailVerified)

		if candidateUser != nil {
			// 将此前由钉钉创建的账号，无感平滑升级为正式域用户名 (如将 manager4123 更新为正式的 dawn)
			updateData := map[string]interface{}{
				"username": username,
			}
			if claims.Email != "" && !strings.Contains(claims.Email, "@dingtalk.local") {
				updateData["email"] = claims.Email
			}
			if realName != "" {
				updateData["real_name"] = realName
			}
			oldUsername := candidateUser.Username
			if err := models.Db.Model(candidateUser).Updates(updateData).Error; err != nil {
				common.ReqBadFailWithMessage(fmt.Sprintf("关联已有账号失败: %v", err), c)
				return
			}
			if dbUser, err = models.GetUserByUsername(username); err != nil {
				common.ReqBadFailWithMessage(fmt.Sprintf("关联已有账号失败: %v", err), c)
				return
			}
			fmt.Printf("[OIDC SSO] 已成功将已有钉钉绑定账号平滑认领升级为正式 Keycloak 域账号: old=%s, new=%s, name=%s\n", oldUsername, username, candidateUser.RealName)
		} else {
			// 4.2 真正的新员工：自动创建本地账号
			passwordHash, err := common.RandomPasswordHash()
			if err != nil {
				common.ReqBadFailWithMessage("自动创建本地用户失败", c)
				return
			}
			newUser := &models.SystemUser{
				Username: username,
				RealName: realName,
				Email:    claims.Email,
				Enable:   1, // 正常启用
				HomePath: "/dashboard/analysis",
				Password: passwordHash,
			}
			// 插入数据库
			if err := newUser.CreateOne(); err != nil {
				common.ReqBadFailWithMessage(fmt.Sprintf("自动创建本地用户失败: %v", err), c)
				return
			}
			if dbUser, err = models.GetUserByUsername(username); err != nil {
				common.ReqBadFailWithMessage(fmt.Sprintf("自动创建本地用户失败: %v", err), c)
				return
			}

			// 记录 SSO 首次自动开户审计日志
			middleware.RecordAuditLogManual(
				c,
				dbUser.ID,
				dbUser.Username,
				dbUser.RealName,
				"用户管理",
				"SSO自动开户",
				c.Request.Method,
				c.Request.URL.Path,
				200,
				0,
				fmt.Sprintf(`{"username":"%s","real_name":"%s","email":"%s","source":"oidc_sso"}`, dbUser.Username, dbUser.RealName, dbUser.Email),
			)
		}
	}

	// 5. 解析 Keycloak 组与角色并映射同步至数据库 user_roles 中间表
	var rolesToAssign []*models.SystemRole

	// 5.1 优先使用 Keycloak claims.Groups 匹配本地 Role
	for _, groupName := range claims.Groups {
		cleanGroup := strings.TrimPrefix(groupName, "/") // 移除路径斜杠如 "/user" -> "user"
		if r, err := models.GetRoleByRoleValue(cleanGroup); err == nil {
			rolesToAssign = append(rolesToAssign, r)
		} else if r, err := models.GetRoleByRoleValue(strings.ToLower(cleanGroup)); err == nil {
			rolesToAssign = append(rolesToAssign, r)
		}
	}

	// 5.2 若 Groups 未匹配到，尝试匹配 Keycloak Realm Roles
	if len(rolesToAssign) == 0 {
		for _, roleVal := range claims.RealmAccess.Roles {
			if r, err := models.GetRoleByRoleValue(roleVal); err == nil {
				rolesToAssign = append(rolesToAssign, r)
			}
		}
	}

	// 5.3 匹配到 Keycloak 角色则同步；没有匹配到且本地也没有角色时，赋予默认普通用户角色
	if len(rolesToAssign) > 0 {
		dbUser, err = assignRoles(dbUser, rolesToAssign)
	} else if len(dbUser.Roles) == 0 {
		dbUser, err = assignDefaultRole(dbUser)
	}
	if err != nil {
		sc.Logger.Error("OIDC 登录分配角色失败", zap.String("username", username), zap.Error(err))
		models.RecordLoginLog(c, username, realName, "OIDC单点", 0, "分配角色失败")
		common.ReqBadFailWithMessage(noRoleMsg, c)
		return
	}

	// 6. 记录 SSO 单点登录成功审计日志
	middleware.RecordAuditLogManual(
		c,
		dbUser.ID,
		dbUser.Username,
		dbUser.RealName,
		"用户认证",
		"SSO登录成功",
		c.Request.Method,
		c.Request.URL.Path,
		200,
		0,
		fmt.Sprintf(`{"auth_type":"oidc_sso","username":"%s","email":"%s"}`, dbUser.Username, dbUser.Email),
	)

	// 7. 调用平台已有的 TokenNext 生成平台原有 JWT 并返回前端
	models.TokenNext(dbUser, c)
}
