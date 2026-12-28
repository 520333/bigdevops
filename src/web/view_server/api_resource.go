package view_server

import (
	"bigdevops/src/common"
	"bigdevops/src/config"
	"bigdevops/src/models"

	"strings"

	"strconv"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
	"gorm.io/gorm"
)

type ResponseResourceCommon struct {
	Total int         `json:"total"`
	Items interface{} `json:"items"`
}

// @Summary      查询服务树节点关联的所有CMDB资源
// @Description  查询服务树节点关联的所有CMDB资源 接口
// @Tags         stree
// @Accept       json
// @Produce      json
// @Success      200 {object} common.BaseResp "查询服务树节点关联的所有CMDB资源 响应结果"
// @Router       /stree/fetchResourceByNode [get]
// @Security     Bearer
func fetchResourceByNode(c *gin.Context) {
	sc := c.MustGet(common.GIN_CTX_CONFIG_CONFIG).(*config.ServerConfig)
	nodeId := c.DefaultQuery("nodeId", "")
	resourceType := c.DefaultQuery("resourceType", "")
	currentPage, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("pageSize", "10"))

	searchKeyword := c.DefaultQuery("keyword", "")
	searchStatus := c.DefaultQuery("status", "")
	searchVendor := c.DefaultQuery("vendor", "")
	searchAccount := c.DefaultQuery("account", "")

	searchType := c.DefaultQuery("type", "")

	offset := 0
	limit := 0
	if pageSize <= 0 {
		pageSize = 10
	}
	limit = pageSize
	if currentPage > 1 {
		offset = (currentPage - 1) * limit
	}

	// 不指定节点和类型时，在所有资源里搜索
	if keyword := strings.TrimSpace(searchKeyword); nodeId == "" && resourceType == "" && keyword != "" {
		searchResources(keyword, c)
		return
	}

	if nodeId == "" || resourceType == "" {
		common.FailWithMessage("nodeId or resourceType empty", c)
		return
	}

	id, _ := strconv.Atoi(nodeId)
	nodeIds, err := models.GetSubtreeNodeIds(uint(id))
	if err != nil {
		sc.Logger.Error("获取下级节点错误", zap.String("树节点", nodeId), zap.Error(err))
		common.FailWithMessage(err.Error(), c)
		return
	}

	// 筛选和分页都在数据库里做
	filter := func(q *gorm.DB, statusColumn string, keywordColumns ...string) *gorm.DB {
		if searchVendor != "" {
			q = q.Where("vendor = ?", searchVendor)
		}
		if searchAccount != "" {
			q = q.Where(likeAny(searchAccount, "account_name"))
		}
		if searchStatus != "" && statusColumn != "" {
			q = q.Where("LOWER("+statusColumn+") = ?", strings.ToLower(searchStatus))
		}
		if searchKeyword != "" {
			q = q.Where(likeAny(searchKeyword, keywordColumns...))
		}
		return q
	}

	var resp ResponseResourceCommon
	switch resourceType {
	case common.RESOURCE_TYPE_ECS:
		q := filter(models.EcsOfNodes(nodeIds), "", ecsKeywordColumns...)
		if searchStatus != "" {
			q = models.EcsStatusIs(q, searchStatus)
		}
		var list []*models.ResourceEcs
		resp, err = pageResources(q, "id", offset, limit, &list)
		for _, ecs := range list {
			ecs.FillFrontAllData()
		}
	case common.RESOURCE_TYPE_ELB:
		q := filter(models.ElbOfNodes(nodeIds), "status", elbKeywordColumns...)
		if searchType != "" {
			q = q.Where("LOWER(load_balancer_type) IN ?", models.LbTypeAliases(searchType))
		}
		resp, err = pageResources(q, "id", offset, limit, &[]*models.ResourceElb{})
	case common.RESOURCE_TYPE_RDS:
		q := filter(models.RdsOfNodes(nodeIds), "db_instance_status", rdsKeywordColumns...)
		resp, err = pageResources(q, "id", offset, limit, &[]*models.ResourceRds{})
	case common.RESOURCE_TYPE_DNS:
		var q *gorm.DB
		if q, err = models.DnsOfNodes(nodeIds); err != nil {
			break
		}
		if searchVendor != "" {
			q = q.Where("vendor = ?", searchVendor)
		}
		if searchType != "" {
			q = q.Where("type = ?", searchType)
		}
		if searchKeyword != "" {
			q = q.Where(dnsKeyword(searchKeyword))
		}
		resp, err = pageResources(q, "updated_at desc, id", offset, limit, &[]*models.ResourceDns{})
	}
	if err != nil {
		sc.Logger.Error("查询节点资源错误", zap.String("树节点", nodeId), zap.String("类型", resourceType), zap.Error(err))
		common.FailWithMessage(err.Error(), c)
		return
	}
	common.OkWithDetailed(resp, "ok", c)
}

// pageResources 统计总数并取一页，dest 是切片指针
func pageResources(q *gorm.DB, order string, offset, limit int, dest interface{}) (resp ResponseResourceCommon, err error) {
	var total int64
	q = q.Session(&gorm.Session{})
	if err = q.Count(&total).Error; err != nil {
		return
	}
	if err = q.Order(order).Offset(offset).Limit(limit).Find(dest).Error; err != nil {
		return
	}
	return ResponseResourceCommon{Total: int(total), Items: dest}, nil
}
