package view_server

import (
	"bigdevops/src/common"
	"bigdevops/src/config"
	"bigdevops/src/models"
	"fmt"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/go-playground/validator/v10"
	"go.uber.org/zap"
)

// @Summary      获取全量系统角色列表
// @Description  获取全量系统角色列表 接口
// @Tags         system-role
// @Accept       json
// @Produce      json
// @Success      200 {object} common.BaseResp "获取全量系统角色列表 响应结果"
// @Router       /system/getRoleListAll [get]
// @Security     Bearer
func getRoleListAll(c *gin.Context) {
	sc := c.MustGet(common.GIN_CTX_CONFIG_CONFIG).(*config.ServerConfig)
	// 数据库中拿到所有的menu列表
	roles, err := models.GetRoleAll()
	if err != nil {
		sc.Logger.Error("去数据库中拿所有的角色错误", zap.Error(err))
		common.ReqBadFailWithMessage(fmt.Sprintf("去数据库中拿所有的角色错误：%v", err.Error()), c)
		return
	}

	for _, role := range roles {
		role := role
		for _, menu := range role.Menus {
			menu.Key = menu.ID
			menu.Value = menu.ID
		}
	}

	common.OkWithDetailed(roles, "ok", c)

}

// withParentMenus 只勾选了子菜单时补上各级父菜单，否则菜单显示不出来
func withParentMenus(menus []*models.SystemMenu) []*models.SystemMenu {
	has := make(map[int]bool, len(menus))
	for _, m := range menus {
		has[int(m.ID)] = true
	}
	for i := 0; i < len(menus); i++ {
		pid := menus[i].Pid
		if pid == 0 || has[pid] {
			continue
		}
		has[pid] = true
		if parent, err := models.GetMenuById(pid); err == nil {
			menus = append(menus, parent)
		}
	}
	return menus
}

// @Summary      创建系统角色
// @Description  创建系统角色 接口
// @Tags         system-role
// @Accept       json
// @Produce      json
// @Success      200 {object} common.BaseResp "创建系统角色 响应结果"
// @Router       /system/createRole [post]
// @Security     Bearer
func createRole(c *gin.Context) {
	// 校验menu字段
	sc := c.MustGet(common.GIN_CTX_CONFIG_CONFIG).(*config.ServerConfig)
	var reqRole models.SystemRole
	err := c.ShouldBindJSON(&reqRole)
	if err != nil {
		sc.Logger.Error("解析新增角色请求失败", zap.Any("角色", reqRole), zap.Error(err))
		common.FailWithMessage(err.Error(), c)
		return
	}

	err = validate.Struct(&reqRole)
	if err != nil {
		if errors, ok := err.(validator.ValidationErrors); ok {
			common.ReqBadFailWithDetailed(errors.Translate(trans), "请求出错", c)
			return
		}
	}

	menus := make([]*models.SystemMenu, 0)
	for _, menuId := range reqRole.MenuIds {
		dbMenu, err := models.GetMenuById(menuId)
		if err != nil {
			sc.Logger.Error("根据id找菜单错误", zap.Any("菜单", reqRole), zap.Error(err))
			common.FailWithMessage(err.Error(), c)
			return
		}
		menus = append(menus, dbMenu)
	}
	reqRole.Menus = withParentMenus(menus)

	// ================= 2. 处理 API 关联 (新增缺失的逻辑) =================
	apis := make([]*models.SystemApi, 0)
	for _, apiId := range reqRole.ApiIds {
		dbApi, err := models.GetApiById(apiId)
		if err != nil {
			sc.Logger.Error("根据id找Api错误", zap.Any("api", reqRole), zap.Error(err))
			common.FailWithMessage(err.Error(), c)
			return
		}
		apis = append(apis, dbApi)
	}
	reqRole.Apis = apis

	err = reqRole.CreateOne()
	if err != nil {
		sc.Logger.Error("创建角色错误", zap.Any("角色", reqRole), zap.Error(err))
		common.FailWithMessage(err.Error(), c)
		return
	}

	if err = models.SyncRolePolicies("", reqRole.RoleValue, apis); err != nil {
		sc.Logger.Error("同步角色权限到Casbin失败", zap.String("角色", reqRole.RoleValue), zap.Error(err))
		common.FailWithMessage("角色已创建，但接口权限没有生效，请编辑该角色重新保存一次", c)
		return
	}

	common.OkWithMessage("创建成功", c)
}

// @Summary      更新系统角色
// @Description  更新系统角色 接口
// @Tags         system-role
// @Accept       json
// @Produce      json
// @Success      200 {object} common.BaseResp "更新系统角色 响应结果"
// @Router       /system/updateRole [post]
// @Security     Bearer
func updateRole(c *gin.Context) {
	// 校验menu字段
	sc := c.MustGet(common.GIN_CTX_CONFIG_CONFIG).(*config.ServerConfig)
	var reqRole models.SystemRole
	err := c.ShouldBindJSON(&reqRole)
	if err != nil {
		sc.Logger.Error("解析更新角色请求失败", zap.Any("角色", reqRole), zap.Error(err))
		common.FailWithMessage(err.Error(), c)
		return
	}

	err = validate.Struct(&reqRole)
	if err != nil {
		if errors, ok := err.(validator.ValidationErrors); ok {
			common.ReqBadFailWithDetailed(errors.Translate(trans), "请求出错", c)
			return
		}
	}

	oldRole, err := models.GetRoleById(int(reqRole.ID))
	if err != nil {
		sc.Logger.Error("根据id找角色错误", zap.Any("角色", reqRole), zap.Error(err))
		common.FailWithMessage(err.Error(), c)
		return
	}
	if reqRole.RoleValue == "" {
		reqRole.RoleValue = oldRole.RoleValue
	}
	if oldRole.RoleValue == sc.SuperRoleName && (reqRole.Status == common.COMMON_STATUS_DISABLE || reqRole.RoleValue != oldRole.RoleValue) {
		common.ReqBadFailWithMessage("超级管理员角色不能停用或改角色值", c)
		return
	}
	menus := make([]*models.SystemMenu, 0)
	for _, menuId := range reqRole.MenuIds {
		dbMenu, err := models.GetMenuById(menuId)
		if err != nil {
			sc.Logger.Error("根据id找菜单错误", zap.Any("菜单", reqRole), zap.Error(err))
			common.FailWithMessage(err.Error(), c)
			return
		}

		menus = append(menus, dbMenu)
	}

	apis := make([]*models.SystemApi, 0)
	apisIdMap := make(map[int]bool)
	for _, ApiId := range reqRole.ApiIds {
		dbApi, err := models.GetApiById(ApiId)
		if err != nil {
			sc.Logger.Error("根据id找菜单错误", zap.Any("菜单", reqRole), zap.Error(err))
			common.FailWithMessage(err.Error(), c)
			return
		}

		apis = append(apis, dbApi)
		apisIdMap[int(dbApi.ID)] = true
	}

	menus = withParentMenus(menus)

	// 更新
	err = reqRole.UpdateMenus(menus)
	if err != nil {
		sc.Logger.Error("更新角色和关联菜单错误", zap.Any("角色", reqRole), zap.Error(err))
		common.FailWithMessage(err.Error(), c)
		return
	}

	err = reqRole.UpdateApis(apis)
	if err != nil {
		sc.Logger.Error("更新角色关联接口错误", zap.Any("apis", reqRole), zap.Error(err))
		common.FailWithMessage(err.Error(), c)
		return
	}

	if err = models.SyncRolePolicies(oldRole.RoleValue, reqRole.RoleValue, apis); err != nil {
		sc.Logger.Error("同步角色权限到Casbin失败", zap.String("角色", reqRole.RoleValue), zap.Error(err))
		common.FailWithMessage("角色已保存，但接口权限没有生效，请重新保存一次", c)
		return
	}
	common.OkWithMessage("更新成功", c)
}

// @Summary      设置角色启用状态
// @Description  设置角色启用状态 接口
// @Tags         system-role
// @Accept       json
// @Produce      json
// @Success      200 {object} common.BaseResp "设置角色启用状态 响应结果"
// @Router       /system/setRoleStatus [post]
// @Security     Bearer
func setRoleStatus(c *gin.Context) {
	// 校验menu字段
	sc := c.MustGet(common.GIN_CTX_CONFIG_CONFIG).(*config.ServerConfig)
	var reqRole models.SetRoleStatusReq
	err := c.ShouldBindJSON(&reqRole)
	if err != nil {
		sc.Logger.Error("解析新增角色请求失败", zap.Any("角色", reqRole), zap.Error(err))
		common.FailWithMessage(err.Error(), c)
		return
	}

	err = validate.Struct(&reqRole)
	if err != nil {
		if errors, ok := err.(validator.ValidationErrors); ok {
			common.ReqBadFailWithDetailed(errors.Translate(trans), "请求出错", c)
			return
		}
	}

	dbRole, err := models.GetRoleById(reqRole.Id)
	if err != nil {
		sc.Logger.Error("根据id找角色错误", zap.Any("角色", reqRole), zap.Error(err))
		common.FailWithMessage(err.Error(), c)
		return
	}
	if reqRole.Status != common.COMMON_STATUS_ENABLE && reqRole.Status != common.COMMON_STATUS_DISABLE {
		common.ReqBadFailWithMessage("角色状态不正确", c)
		return
	}
	if dbRole.RoleValue == sc.SuperRoleName && reqRole.Status == common.COMMON_STATUS_DISABLE {
		common.ReqBadFailWithMessage("超级管理员角色不能停用", c)
		return
	}
	dbRole.Status = reqRole.Status

	// 更新
	err = dbRole.UpdateMenus(dbRole.Menus)
	if err != nil {
		sc.Logger.Error("跟新角色和关联菜单错误", zap.Any("角色", reqRole), zap.Error(err))
		common.FailWithMessage(err.Error(), c)
		return
	}
	common.OkWithMessage("更新成功", c)
}

// @Summary      删除系统角色
// @Description  删除系统角色 接口
// @Tags         system-role
// @Accept       json
// @Produce      json
// @Success      200 {object} common.BaseResp "删除系统角色 响应结果"
// @Router       /system/deleteRole/{id} [delete]
// @Security     Bearer
func deleteRole(c *gin.Context) {
	sc := c.MustGet(common.GIN_CTX_CONFIG_CONFIG).(*config.ServerConfig)
	id := c.Param("id")
	sc.Logger.Info("删除角色", zap.Any("id", id))
	intVar, _ := strconv.Atoi(id)

	dbRole, err := models.GetRoleById(intVar)
	if err != nil {
		sc.Logger.Error("根据id找角色错误", zap.Any("角色", id), zap.Error(err))
		common.FailWithMessage(err.Error(), c)
		return
	}
	if dbRole.RoleValue == sc.SuperRoleName {
		common.ReqBadFailWithMessage("超级管理员角色不能删除", c)
		return
	}
	err = dbRole.DeleteOne()
	if err != nil {
		sc.Logger.Error("删除角色错误", zap.Any("角色", id), zap.Error(err))
		common.FailWithMessage(err.Error(), c)
		return
	}
	if err = models.SyncRolePolicies(dbRole.RoleValue, "", nil); err != nil {
		sc.Logger.Error("清理角色的Casbin权限失败", zap.String("角色", dbRole.RoleValue), zap.Error(err))
	}
	common.OkWithMessage("删除成功", c)
}

// @Summary      设置角色成员
// @Description  设置角色成员用户列表 接口
// @Tags         system-role
// @Accept       json
// @Produce      json
// @Router       /system/setRoleUsers [post]
func setRoleUsers(c *gin.Context) {
	var req struct {
		RoleID  int   `json:"roleId" binding:"required"`
		UserIds []int `json:"userIds"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ReqBadFailWithMessage("请求参数错误: "+err.Error(), c)
		return
	}

	dbRole, err := models.GetRoleById(req.RoleID)
	if err != nil {
		common.ReqBadFailWithMessage("根据 ID 查找角色失败", c)
		return
	}

	var users []*models.SystemUser
	if len(req.UserIds) > 0 {
		models.Db.Where("id IN ?", req.UserIds).Find(&users)
	}

	if err := dbRole.UpdateUsers(users); err != nil {
		common.FailWithMessage("更新角色成员失败: "+err.Error(), c)
		return
	}

	common.OkWithMessage("设置角色成员成功", c)
}
