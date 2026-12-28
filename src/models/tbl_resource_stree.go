package models

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type StreeNode struct {
	Model
	Title  string `json:"title" gorm:"type:varchar(50);comment:名称"`
	Pid    uint   `json:"pId" gorm:"comment:父级ID 树用的"`
	Level  int    `json:"level" gorm:"comment:层级"`
	IsLeaf bool   `json:"isLeaf" gorm:";comment:类型 0=否 1=是"`
	Desc   string `json:"desc" gorm:"comment:描述"`

	OpsAdmins                []*SystemUser     `json:"ops_admins" gorm:"many2many:resource_stree_ops_admins;comment:运维负责人列表"`
	BindEcss                 []*ResourceEcs    `json:"bind_ecss,omitempty" gorm:"many2many:resource_stree_bind_ecss;"`
	BindElbs                 []*ResourceElb    `json:"bind_elbs,omitempty" gorm:"many2many:resource_stree_bind_elbs;comment:绑定的服务树节点"`
	BindRds                  []*ResourceRds    `json:"bind_rdss,omitempty" gorm:"many2many:resource_stree_bind_rdss;comment:绑定的服务树节点"`
	BindDnss                 []*ResourceDns    `json:"bind_dnss,omitempty" gorm:"many2many:resource_stree_bind_dnss;comment:绑定的服务树节点"`
	EcsNum                   int               `json:"ecsNum" gorm:"-"`
	NodeNum                  int               `json:"nodeNum" gorm:"-"`     // 子节点数量
	LeafNodeNum              int               `json:"leafNodeNum" gorm:"-"` // 叶子节点数量
	EcsCpuTotal              int               `json:"ecsCpuTotal" gorm:"-"`
	EcsMemoryTotal           int               `json:"ecsMemoryTotal" gorm:"-"`
	EcsDiskTotal             int               `json:"ecsDiskTotal" gorm:"-"`
	GroupByVendor            []*EchartsOneItem `json:"groupByVendor,omitempty" gorm:"-"`
	GroupByZoneId            []*EchartsOneItem `json:"groupByZoneId,omitempty" gorm:"-"`
	GroupByOSNameOrderKeys   []string          `json:"groupByOSNameOrderKeys,omitempty" gorm:"-"`
	GroupByOSNameOrderValues []int             `json:"groupByOSNameOrderValues,omitempty" gorm:"-"`

	// elb  统计字段 (不存入数据库，仅供前端展示)
	ElbNum                        int               `json:"elbNum" gorm:"-"`
	ElbBandWidthTotal             int               `json:"elbBandWidthTotal" gorm:"-"`
	GroupByVendorElb              []*EchartsOneItem `json:"groupByVendorElb,omitempty" gorm:"-"`
	GroupByZoneIdElb              []*EchartsOneItem `json:"groupByZoneIdElb,omitempty" gorm:"-"`
	GroupByLoadBalancerTypeKeys   []string          `json:"groupByLoadBalancerTypeKeys,omitempty" gorm:"-"`
	GroupByLoadBalancerTypeValues []int             `json:"groupByLoadBalancerTypeValues,omitempty" gorm:"-"`

	// rds 统计字段 (不存入数据库，仅供前端展示)
	RdsNum                 int               `json:"rdsNum" gorm:"-"`
	GroupByVendorRds       []*EchartsOneItem `json:"groupByVendorRds,omitempty" gorm:"-"`
	GroupByRdsEngineKeys   []string          `json:"groupByRdsEngineKeys,omitempty" gorm:"-"`
	GroupByRdsEngineValues []int             `json:"groupByRdsEngineValues,omitempty" gorm:"-"`

	// dns 统计字段 (不存入数据库，仅供前端展示)
	DnsNum               int               `json:"dnsNum" gorm:"-"`
	GroupByVendorDns     []*EchartsOneItem `json:"groupByVendorDns,omitempty" gorm:"-"`
	GroupByDnsTypeKeys   []string          `json:"groupByDnsTypeKeys,omitempty" gorm:"-"`
	GroupByDnsTypeValues []int             `json:"groupByDnsTypeValues,omitempty" gorm:"-"`

	OpsAdminUsers []string `json:"ops_admin_users" gorm:"-"`

	Children []*StreeNode `json:"children" gorm:"-"`
	Key      uint         `json:"key" gorm:"-"`
	NodePath string       `json:"nodePath" gorm:"-"`
}

func (obj *StreeNode) Create() error {
	return Db.Create(obj).Error
}

func (obj *StreeNode) DeleteOne() error {
	return Db.Select(clause.Associations).Unscoped().Delete(obj).Error
}

func (obj *StreeNode) CreateOne() error {
	return Db.Create(obj).Error
}

func (obj *StreeNode) UpdateOne() error {
	return Db.Updates(obj).Error
}

func (obj *StreeNode) FillFrontAllData() {
	obj.Key = obj.ID
	obj.GetFullNodePath()
	obj.FillFrontResource()
	//obj.SetEcsNum()
	obj.BindEcsData()
	obj.BindElbData()
	obj.BindRdsData()
	obj.BindDnsData()
}

func (obj *StreeNode) SetEcsNum() {
	num, _ := obj.GetBindEcsNum()
	obj.EcsNum = num
}

func (obj *StreeNode) FillFrontResource() {
	for _, ecs := range obj.BindEcss {
		ecs := ecs
		ecs.Key = fmt.Sprintf("%d", ecs.ID)
	}
}

func (obj *StreeNode) GetFullNodePath() error {
	fatherTitles := []string{obj.Title}
	node := obj
	visited := map[uint]bool{obj.ID: true}
	for node.Pid > 0 {
		if visited[node.Pid] {
			return fmt.Errorf("节点 %d 的上级关系成环", obj.ID)
		}
		visited[node.Pid] = true
		father, err := GetStreeNodeById(int(node.Pid))
		if err != nil {
			return err
		}
		fatherTitles = append(fatherTitles, father.Title)
		node = father
	}
	nodePath := ""
	num := len(fatherTitles)
	for i := num - 1; i >= 0; i-- {
		title := fatherTitles[i]
		if nodePath == "" {
			nodePath = title
			continue
		}
		nodePath = fmt.Sprintf("%s.%s", nodePath, title)
	}
	//if nodePath != "" {
	//	nodePath = fmt.Sprintf("%s.%s", nodePath, obj.Title)
	//
	//} else {
	//	nodePath = obj.Title
	//}

	obj.NodePath = nodePath
	return nil
}

// GetAllLeafNodes 获取所有子孙节点（为了不改动其他地方的名字，方法名保持不变，但逻辑改为获取所有节点）
func GetAllLeafNodes(pid int) (objs []*StreeNode, err error) {
	return getDescendants(pid, map[uint]bool{uint(pid): true})
}

// getDescendants visited 记录已经走过的节点，父子关系成环时不会无限递归
func getDescendants(pid int, visited map[uint]bool) (objs []*StreeNode, err error) {
	children, err := GetStreeNodesByPId(pid)
	if err != nil {
		return nil, err
	}

	for _, child := range children {
		if visited[child.ID] {
			continue
		}
		visited[child.ID] = true
		// 无论它是目录还是叶子，先把自己装入结果集
		objs = append(objs, child)

		// 如果不是叶子，说明下面可能还有子节点，继续往下掏
		if !child.IsLeaf {
			leaves, err := getDescendants(int(child.ID), visited)
			if err != nil {
				return nil, err
			}
			objs = append(objs, leaves...)
		}
	}

	return objs, nil
}

// ClearProtected 清掉请求里不允许直接写入的关联数据。负责人用 ops_admin_users 传，资源走绑定接口
func (obj *StreeNode) ClearProtected() {
	obj.OpsAdmins = nil
	obj.BindEcss = nil
	obj.BindElbs = nil
	obj.BindRds = nil
	obj.BindDnss = nil
}

// CheckStreeNodeParent 检查能否把节点放到 pid 下，新建时 id 传 0
func CheckStreeNodeParent(id, pid uint) error {
	visited := map[uint]bool{}
	for cur := pid; cur != 0; {
		if cur == id {
			return fmt.Errorf("不能把节点放到自己或自己的下级节点下")
		}
		if visited[cur] {
			return fmt.Errorf("父节点的上级关系成环，请先修复")
		}
		visited[cur] = true
		var node StreeNode
		if err := Db.Select("id", "pid").Where("id = ?", cur).First(&node).Error; err != nil {
			if err == gorm.ErrRecordNotFound {
				return fmt.Errorf("父节点不存在")
			}
			return fmt.Errorf("数据库错误%v", err)
		}
		cur = node.Pid
	}
	return nil
}

// CheckStreeNodeTitle 同一个父节点下不能重名，id 是要排除的节点自己
func CheckStreeNodeTitle(id, pid uint, title string) error {
	var count int64
	if err := Db.Model(&StreeNode{}).Where("pid = ? AND title = ? AND id <> ?", pid, title, id).Count(&count).Error; err != nil {
		return fmt.Errorf("数据库错误%v", err)
	}
	if count > 0 {
		return fmt.Errorf("同一父节点下已存在同名节点：%s", title)
	}
	return nil
}

// DnsSources 各节点的域名来源：手动绑定了域名的节点只用绑定的，其余节点用自己的 ECS/ELB 反查
func DnsSources(nodes []*StreeNode) (dnsIds []uint, ecsIds, elbIds []string) {
	for _, node := range nodes {
		if len(node.BindDnss) > 0 {
			for _, dns := range node.BindDnss {
				dnsIds = append(dnsIds, dns.ID)
			}
			continue
		}
		for _, ecs := range node.BindEcss {
			if ecs.InstanceId != "" {
				ecsIds = append(ecsIds, ecs.InstanceId)
			}
		}
		for _, elb := range node.BindElbs {
			if elb.LoadBalancerId != "" {
				elbIds = append(elbIds, elb.LoadBalancerId)
			}
		}
	}
	return
}

// diskSizeRegexp 匹配 "d-1(100G)" 里的容量；旧版 Agent 只写了数字，如 "100"
var diskSizeRegexp = regexp.MustCompile(`\((\d+)[^)]*\)$|^(\d+)$`)

func diskSizeGB(disk string) int {
	m := diskSizeRegexp.FindStringSubmatch(disk)
	if m == nil {
		return 0
	}
	size, _ := strconv.Atoi(m[1] + m[2])
	return size
}

func (obj *StreeNode) GetBindEcsNum() (allNum int, err error) {
	allNodes := []*StreeNode{obj}
	childrens, err := GetAllLeafNodes(int(obj.ID))
	if err != nil {
		return
	}

	allResourceIdsMap := map[uint]struct{}{}
	if childrens != nil {
		allNodes = append(allNodes, childrens...)
	}
	for _, node := range allNodes {
		node := node
		if node.BindEcss == nil {
			continue
		}
		for _, obj := range node.BindEcss {
			obj := obj
			allResourceIdsMap[obj.ID] = struct{}{}
		}

	}
	return len(allResourceIdsMap), nil
}

// BindEcsData 填充统计数据
func (obj *StreeNode) BindEcsData() {
	allNum := 0
	groupByVendor := make(map[string]int)
	groupByZoneId := make(map[string]int)
	groupByOSName := make(map[string]int)

	allNodes := []*StreeNode{obj}

	childrens, err := GetAllLeafNodes(int(obj.ID))
	if err != nil {
		return
	}

	if childrens != nil {
		allNodes = append(allNodes, childrens...)
	}

	allResourceIdsMap := map[uint]struct{}{}

	// 🌟 新增：专门用两个变量分开统计目录和叶子
	dirCount := 0
	leafCount := 0

	for _, node := range allNodes {
		// 🌟 核心修复：排除当前节点自身，分别统计目录和叶子
		if node.ID != obj.ID {
			if node.IsLeaf {
				leafCount++
			} else {
				dirCount++
			}
		}

		if node.BindEcss == nil {
			continue
		}

		for _, ecsObj := range node.BindEcss {
			// 资源去重统计
			if _, exists := allResourceIdsMap[ecsObj.ID]; !exists {
				groupByVendor[ecsObj.Vendor]++
				groupByOSName[ecsObj.OSName]++
				groupByZoneId[ecsObj.ZoneId]++
				obj.EcsCpuTotal += ecsObj.Cpu
				obj.EcsMemoryTotal += (ecsObj.Memory + 512) / 1024
				for _, disk := range ecsObj.DiskIds {
					obj.EcsDiskTotal += diskSizeGB(disk)
				}
				allResourceIdsMap[ecsObj.ID] = struct{}{}
			}
		}
	}

	// 🌟 将分开统计的结果赋值
	obj.LeafNodeNum = leafCount
	obj.NodeNum = dirCount // 这里的 NodeNum 现在只代表“目录节点”的数量了

	allNum = len(allResourceIdsMap)
	obj.EcsNum = allNum

	// ----- 下面的图表数据组装逻辑保持不变 -----
	arrGroupByVendor := make([]*EchartsOneItem, 0)
	arrGroupByZoneId := make([]*EchartsOneItem, 0)

	for name, value := range groupByVendor {
		arrGroupByVendor = append(arrGroupByVendor, &EchartsOneItem{
			Name:  name,
			Value: value,
		})
	}
	for name, value := range groupByZoneId {
		arrGroupByZoneId = append(arrGroupByZoneId, &EchartsOneItem{
			Name:  name,
			Value: value,
		})
	}

	var osNameKeys []string
	var osNameValues []int
	for name := range groupByOSName {
		osNameKeys = append(osNameKeys, name)
	}
	sort.Strings(osNameKeys)

	for _, name := range osNameKeys {
		osNameValues = append(osNameValues, groupByOSName[name])
	}

	obj.GroupByVendor = arrGroupByVendor
	obj.GroupByZoneId = arrGroupByZoneId
	obj.GroupByOSNameOrderKeys = osNameKeys
	obj.GroupByOSNameOrderValues = osNameValues

	return
}

func (obj *StreeNode) BindElbData() {
	allNum := 0
	groupByVendor := make(map[string]int)
	groupByLoadBalancerType := make(map[string]int)
	groupByZoneId := make(map[string]int)

	allNodes := []*StreeNode{obj}

	childrens, err := GetAllLeafNodes(int(obj.ID))
	if err != nil {
		return
	}

	if childrens != nil {
		allNodes = append(allNodes, childrens...)
	}

	allResourceIdsMap := map[uint]struct{}{}

	// 🌟 新增：专门用两个变量分开统计目录和叶子
	dirCount := 0
	leafCount := 0

	for _, node := range allNodes {
		// 🌟 核心修复：排除当前节点自身，分别统计目录和叶子
		if node.ID != obj.ID {
			if node.IsLeaf {
				leafCount++
			} else {
				dirCount++
			}
		}

		if node.BindElbs == nil {
			continue
		}

		for _, elbObj := range node.BindElbs {
			// 资源去重统计
			if _, exists := allResourceIdsMap[elbObj.ID]; !exists {
				groupByVendor[elbObj.Vendor]++
				groupByLoadBalancerType[elbObj.LoadBalancerType]++
				groupByZoneId[elbObj.ZoneId]++
				allResourceIdsMap[elbObj.ID] = struct{}{}
			}
		}
	}

	allNum = len(allResourceIdsMap)
	obj.ElbNum = allNum

	// ----- 下面的图表数据组装逻辑保持不变 -----
	arrGroupByVendor := make([]*EchartsOneItem, 0)
	arrGroupByZoneId := make([]*EchartsOneItem, 0)

	for name, value := range groupByVendor {
		arrGroupByVendor = append(arrGroupByVendor, &EchartsOneItem{
			Name:  name,
			Value: value,
		})
	}
	for name, value := range groupByZoneId {
		arrGroupByZoneId = append(arrGroupByZoneId, &EchartsOneItem{
			Name:  name,
			Value: value,
		})
	}

	var elbTypeKeys []string
	var elbTypeValues []int
	for name := range groupByLoadBalancerType {
		elbTypeKeys = append(elbTypeKeys, name)
	}
	sort.Strings(elbTypeKeys)

	for _, name := range elbTypeKeys {
		elbTypeValues = append(elbTypeValues, groupByLoadBalancerType[name])
	}

	obj.GroupByVendorElb = arrGroupByVendor
	obj.GroupByZoneIdElb = arrGroupByZoneId
	obj.GroupByLoadBalancerTypeKeys = elbTypeKeys
	obj.GroupByLoadBalancerTypeValues = elbTypeValues

	return
}

func (obj *StreeNode) BindRdsData() {
	allNum := 0
	groupByVendor := make(map[string]int)
	groupByEngine := make(map[string]int)

	allNodes := []*StreeNode{obj}

	childrens, err := GetAllLeafNodes(int(obj.ID))
	if err != nil {
		return
	}

	if childrens != nil {
		allNodes = append(allNodes, childrens...)
	}

	allResourceIdsMap := map[uint]struct{}{}

	for _, node := range allNodes {
		// ⚠️ 注意：这里如果你之前没加 Preload("BindRds")，需要在获取树节点时加上，否则 node.BindRds 会是 nil
		if node.BindRds == nil {
			continue
		}

		for _, rdsObj := range node.BindRds {
			// 资源去重统计 (防止同一个 RDS 挂在子节点，又被父节点统计一次)
			if _, exists := allResourceIdsMap[rdsObj.ID]; !exists {
				groupByVendor[rdsObj.Vendor]++
				// 有些引擎名字可能带版本号，如果你只想统计大类，可以在这里做字符串截取，这里直接用原始引擎名
				groupByEngine[rdsObj.Engine]++
				allResourceIdsMap[rdsObj.ID] = struct{}{}
			}
		}
	}

	allNum = len(allResourceIdsMap)
	obj.RdsNum = allNum

	// ----- 图表数据组装 -----
	arrGroupByVendor := make([]*EchartsOneItem, 0)
	for name, value := range groupByVendor {
		arrGroupByVendor = append(arrGroupByVendor, &EchartsOneItem{
			Name:  name,
			Value: value,
		})
	}

	var engineKeys []string
	var engineValues []int
	for name := range groupByEngine {
		engineKeys = append(engineKeys, name)
	}
	sort.Strings(engineKeys)

	for _, name := range engineKeys {
		engineValues = append(engineValues, groupByEngine[name])
	}

	obj.GroupByVendorRds = arrGroupByVendor
	obj.GroupByRdsEngineKeys = engineKeys
	obj.GroupByRdsEngineValues = engineValues

	return
}

func (obj *StreeNode) BindDnsData() {
	allNodes := []*StreeNode{obj}

	childrens, err := GetAllLeafNodes(int(obj.ID))
	if err == nil && childrens != nil {
		allNodes = append(allNodes, childrens...)
	}

	var dnsList []ResourceDns
	dnsIds, ecsIds, elbIds := DnsSources(allNodes)
	if len(dnsIds) > 0 || len(ecsIds) > 0 || len(elbIds) > 0 {
		Db.Where("id IN ? OR ecs_instance_id IN ? OR associated_instance_id IN ?", dnsIds, ecsIds, elbIds).Find(&dnsList)
	}

	obj.DnsNum = len(dnsList)
	if obj.DnsNum == 0 {
		return
	}

	// 开始分类统计
	groupByVendor := make(map[string]int)
	groupByType := make(map[string]int)

	for _, dns := range dnsList {
		groupByVendor[dns.Vendor]++
		groupByType[dns.Type]++
	}

	// 格式化为前端 Echarts 需要的数据结构
	arrGroupByVendor := make([]*EchartsOneItem, 0)
	for name, value := range groupByVendor {
		arrGroupByVendor = append(arrGroupByVendor, &EchartsOneItem{
			Name:  name,
			Value: value,
		})
	}
	obj.GroupByVendorDns = arrGroupByVendor

	var typeKeys []string
	var typeValues []int
	// 保证图表顺序稳定
	for name := range groupByType {
		typeKeys = append(typeKeys, name)
	}
	sort.Strings(typeKeys)
	for _, name := range typeKeys {
		typeValues = append(typeValues, groupByType[name])
	}

	obj.GroupByDnsTypeKeys = typeKeys
	obj.GroupByDnsTypeValues = typeValues
}

func GetStreeNodeAll() (sn []*StreeNode, err error) {
	err = Db.Find(&sn).Error
	return
}

func GetStreeNodeByLevel(level int) (sn []*StreeNode, err error) {
	err = Db.Where("level = ?", level).Preload("OpsAdmins").Preload("BindEcss").Preload("BindElbs").Preload("BindRds").Preload("BindDnss").Find(&sn).Error
	return
}

func GetStreeNodeAllLeaf() (sn []*StreeNode, err error) {
	err = Db.Where("is_leaf = 1").Preload("OpsAdmins").Preload("BindEcss").Preload("BindElbs").Preload("BindRds").Preload("BindDnss").Find(&sn).Error
	return
}

func GetStreeNodeById(id int) (*StreeNode, error) {
	var dbStreeNode StreeNode
	err := Db.Where("id = ? ", id).Preload("OpsAdmins").Preload("BindEcss").Preload("BindElbs").Preload("BindRds").Preload("BindDnss").First(&dbStreeNode).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, fmt.Errorf("StreeNode不存在")
		}
		return nil, fmt.Errorf("数据库错误%v", err)
	}
	return &dbStreeNode, nil
}

func GetStreeNodesByPId(pid int) (dbObjs []*StreeNode, err error) {
	err = Db.Where("pid = ? ", pid).Preload("OpsAdmins").Preload("BindEcss").Preload("BindElbs").Preload("BindRds").Preload("BindDnss").Find(&dbObjs).Error
	return
}

func (obj *StreeNode) UpdateStreeNode() error {
	return Db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(obj).Updates(obj).Error; err != nil {
			return err
		}
		return tx.Model(obj).Association("OpsAdmins").Replace(obj.OpsAdmins)
	})
}

func GetStreeNodeByIds(ids []int) (sn []*StreeNode, err error) {
	err = Db.Where("id IN ?", ids).Preload("OpsAdmins").Preload("BindEcss").Preload("BindDnss").Find(&sn).Error
	return
}
