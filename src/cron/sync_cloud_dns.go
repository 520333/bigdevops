package cron

import (
	"bigdevops/src/models"
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/gammazero/workerpool"
	"github.com/go-resty/resty/v2"
	"go.uber.org/zap"
)

// GodaddyRecord 对应 GoDaddy API 返回的记录结构
type GodaddyRecord struct {
	Name string `json:"name"`
	Type string `json:"type"`
	Data string `json:"data"`
	TTL  int    `json:"ttl"`
}

// RunSyncCloudResourceDns DNS 同步主入口
func (cm *CronManager) RunSyncCloudResourceDns(ctx context.Context) {
	cm.Sc.Logger.Info("DNS 同步任务开始....")
	if cm.Sc.PublicCloudSyncC == nil {
		cm.Sc.Logger.Error("【严重错误】PublicCloudSyncC 配置完全为空，请检查 server.yml 缩进")
		return
	}

	godaddy := cm.Sc.PublicCloudSyncC.GodaddyDns
	if godaddy == nil {
		cm.Sc.Logger.Error("【严重错误】GodaddyDns 节点为 nil，请检查是否在 public_cloud_sync 节点下")
	} else {
		cm.Sc.Logger.Info("DNS 配置检测",
			zap.Bool("GoDaddyEnabled", godaddy.Enable),
			zap.Int("DomainsCount", len(godaddy.Domains)))
	}

	cm.SetDnsSynced(false)      // 标记开始
	defer cm.SetDnsSynced(true) // 确保无论如何最后都会置回 true

	allDns := &sync.Map{}

	// 初始化 workerpool，并发数设为 5 (可根据实际情况调整)
	wp := workerpool.New(5)

	// 1. 提交 GoDaddy 同步任务（按单个域名粒度投递）
	if cm.Sc.PublicCloudSyncC.GodaddyDns != nil && cm.Sc.PublicCloudSyncC.GodaddyDns.Enable {
		domains := cm.Sc.PublicCloudSyncC.GodaddyDns.Domains
		if len(domains) == 0 {
			allDomains, err := cm.GetAllGodaddyDomains()
			if err != nil {
				cm.markFetchFailed(allDns)
				cm.Sc.Logger.Error("【GoDaddy】自动获取全量域名列表失败", zap.Error(err))
			} else {
				domains = allDomains
				cm.Sc.Logger.Info("【GoDaddy】未指定域名列表，已自动从账号下拉取所有有效域名", zap.Int("域名数量", len(domains)), zap.Strings("域名列表", domains))
			}
		}

		for _, domain := range domains {
			domain := domain // 避免闭包变量捕获问题
			wp.Submit(func() {
				cm.RunSyncOneDomainGodaddy(domain, allDns)
			})
		}
	}

	// 2. 提交 Dynadot 同步任务（按单个域名粒度投递）
	if cm.Sc.PublicCloudSyncC.DynadotDns != nil && cm.Sc.PublicCloudSyncC.DynadotDns.Enable {
		for _, domain := range cm.Sc.PublicCloudSyncC.DynadotDns.Domains {
			domain := domain // 避免闭包变量捕获问题
			wp.Submit(func() {
				cm.RunSyncOneDomainDynadot(domain, allDns)
			})
		}
	}

	// 阻塞等待所有域名的 API 抓取任务完成
	wp.StopWait()

	// 3. 增量对比与入库逻辑
	cm.RunSyncCloudResourceDnsToDb(allDns)
}

// GodaddyDomainItem 对应 GoDaddy 获取域名列表 API 的单个域名结构
type GodaddyDomainItem struct {
	Domain string `json:"domain"`
	Status string `json:"status"`
}

// GetAllGodaddyDomains 从 GoDaddy API 获取当前账号下的所有有效域名
func (cm *CronManager) GetAllGodaddyDomains() ([]string, error) {
	config := cm.Sc.PublicCloudSyncC.GodaddyDns
	client := resty.New()
	var items []GodaddyDomainItem

	resp, err := client.R().
		SetHeader("Authorization", fmt.Sprintf("sso-key %s:%s", config.AccessKeyId, config.AccessKeySecret)).
		SetResult(&items).
		Get("https://api.godaddy.com/v1/domains?statuses=ACTIVE&limit=1000")

	if err != nil {
		return nil, fmt.Errorf("请求 GoDaddy API 失败: %w", err)
	}
	if resp.IsError() {
		return nil, fmt.Errorf("GoDaddy API 返回异常状态码 %d, 响应: %s", resp.StatusCode(), resp.String())
	}

	domains := make([]string, 0, len(items))
	for _, item := range items {
		if strings.TrimSpace(item.Domain) != "" {
			domains = append(domains, item.Domain)
		}
	}
	return domains, nil
}

// RunSyncOneDomainGodaddy 同步单个 GoDaddy 域名记录
func (cm *CronManager) RunSyncOneDomainGodaddy(domain string, allDns *sync.Map) {
	config := cm.Sc.PublicCloudSyncC.GodaddyDns
	client := resty.New()
	var records []GodaddyRecord

	// 1. 调用 GoDaddy API
	resp, err := client.R().
		SetHeader("Authorization", fmt.Sprintf("sso-key %s:%s", config.AccessKeyId, config.AccessKeySecret)).
		SetResult(&records).
		Get(fmt.Sprintf("https://api.godaddy.com/v1/domains/%s/records", domain))

	if err != nil || resp.IsError() {
		cm.markFetchFailed(allDns)
		cm.Sc.Logger.Error("同步 GoDaddy 记录失败", zap.String("domain", domain), zap.Error(err))
		return
	}

	// 2. 转换并存入全量 Map
	for _, rec := range records {
		dnsObj := &models.ResourceDns{
			Vendor: "godaddy",
			Domain: domain,
			Name:   rec.Name,
			Type:   rec.Type,
			Value:  rec.Data,
			TTL:    rec.TTL,
		}
		dnsObj.Hash = dnsObj.GenHash()

		// 注意：此处不查库，统一推迟到入库对比阶段，防止并发打挂数据库
		allDns.Store(dnsObj.Key(), dnsObj)
	}
}

// RunSyncOneDomainDynadot 同步单个 Dynadot 域名记录
func (cm *CronManager) RunSyncOneDomainDynadot(domain string, allDns *sync.Map) {
	// config := cm.Sc.PublicCloudSyncC.DynadotDns
	// TODO: 实现 Dynadot API 的具体调用逻辑

	// 示例解析数据
	dnsObj := &models.ResourceDns{
		Vendor: "dynadot",
		Domain: domain,
		// ... 填充 Name, Type, Value, TTL
	}
	dnsObj.Hash = dnsObj.GenHash()

	allDns.Store(dnsObj.Key(), dnsObj)
}

// diffDns 对比云上和本地的解析记录
// 先按记录值匹配；同一名称和类型下剩余的两两配对，视为修改了记录值，沿用本地 ID，服务树绑定不会丢
func diffDns(remote, local []*models.ResourceDns) (toAdd, toMod, toDel []*models.ResourceDns) {
	type group struct{ domain, name, recordType string }
	groupOf := func(d *models.ResourceDns) group { return group{d.Domain, d.Name, d.Type} }

	localByKey := make(map[string]*models.ResourceDns, len(local))
	for _, d := range local {
		if _, ok := localByKey[d.Key()]; ok {
			toDel = append(toDel, d) // 完全重复的记录
			continue
		}
		localByKey[d.Key()] = d
	}
	modify := func(d, old *models.ResourceDns) {
		d.ID, d.CreatedAt = old.ID, old.CreatedAt
		toMod = append(toMod, d)
	}

	var unmatched []*models.ResourceDns
	for _, d := range remote {
		old, ok := localByKey[d.Key()]
		if !ok {
			unmatched = append(unmatched, d)
			continue
		}
		delete(localByKey, d.Key())
		if old.Hash != d.Hash {
			modify(d, old)
		}
	}
	rest := make(map[group][]*models.ResourceDns)
	for _, d := range local {
		if localByKey[d.Key()] == d {
			rest[groupOf(d)] = append(rest[groupOf(d)], d)
		}
	}
	for _, d := range unmatched {
		g := groupOf(d)
		if len(rest[g]) == 0 {
			toAdd = append(toAdd, d)
			continue
		}
		modify(d, rest[g][0])
		rest[g] = rest[g][1:]
	}
	for _, list := range rest {
		toDel = append(toDel, list...)
	}
	return toAdd, toMod, toDel
}

// dnsSynced 该域名是否启用了同步，没有同步的域名不能删除本地记录
func (cm *CronManager) dnsSynced(d *models.ResourceDns) bool {
	c := cm.Sc.PublicCloudSyncC
	if d.Vendor != "godaddy" || c == nil || c.GodaddyDns == nil || !c.GodaddyDns.Enable {
		return false
	}
	if len(c.GodaddyDns.Domains) == 0 {
		return true // 没有指定域名时同步账号下的全部域名
	}
	for _, domain := range c.GodaddyDns.Domains {
		if strings.EqualFold(domain, d.Domain) {
			return true
		}
	}
	return false
}

// RunSyncCloudResourceDnsToDb 处理全量数据与本地数据的比对并执行数据库操作
func (cm *CronManager) RunSyncCloudResourceDnsToDb(allDns *sync.Map) {
	start := time.Now()
	fetchFailed := cm.takeFetchFailed(allDns)
	var local []*models.ResourceDns
	if err := models.Db.Order("id").Find(&local).Error; err != nil {
		cm.Sc.Logger.Error("获取本地 DNS 失败，本轮不同步", zap.Error(err))
		return
	}
	var remote []*models.ResourceDns
	allDns.Range(func(_, v interface{}) bool {
		remote = append(remote, v.(*models.ResourceDns))
		return true
	})

	toAdd, toMod, toDel := diffDns(remote, local)
	var suAddNum, suModNum, suDelNum int
	logFail := func(action string, d *models.ResourceDns, err error) {
		cm.Sc.Logger.Error(action+" DNS 记录失败", zap.Error(err),
			zap.String("domain", d.Domain), zap.String("name", d.Name), zap.String("type", d.Type))
	}

	// 执行数据库变更 (按序: 新增 -> 更新 -> 删除)，入库前先计算关联的资产
	for _, obj := range toAdd {
		cm.associateDnsWithAsset(obj)
		if err := obj.CreateOne(); err != nil {
			logFail("新增", obj, err)
			continue
		}
		suAddNum++
	}
	for _, obj := range toMod {
		cm.associateDnsWithAsset(obj)
		if err := obj.UpdateOne(); err != nil {
			logFail("更新", obj, err)
			continue
		}
		suModNum++
	}
	for _, obj := range toDel {
		if fetchFailed || !cm.dnsSynced(obj) {
			continue
		}
		if err := obj.DeleteOne(); err != nil {
			logFail("删除", obj, err)
			continue
		}
		suDelNum++
	}

	// ====================================================================
	// 👇 核心补丁：存量未关联 DNS 的强行补偿逻辑 (破除 Hash 没变导致不关联的死角)
	// ====================================================================
	var unlinkedDnsList []models.ResourceDns
	// 捞出所有目前还没关联上底层资产的 DNS
	models.Db.Where("associated_instance_id = '' OR associated_instance_id IS NULL").Find(&unlinkedDnsList)

	compensationNum := 0
	for _, unlinked := range unlinkedDnsList {
		dnsPtr := &unlinked
		cm.associateDnsWithAsset(dnsPtr)

		// 如果这次兜底匹配到了资产，直接执行更新！
		if dnsPtr.AssociatedInstanceId != "" {
			if err := dnsPtr.UpdateOne(); err == nil {
				compensationNum++
				cm.Sc.Logger.Info("DNS 存量记录终于匹配上资产了！",
					zap.String("domain", dnsPtr.Domain),
					zap.String("name", dnsPtr.Name),
					zap.String("type", dnsPtr.Type),
					zap.String("value", dnsPtr.Value),
					zap.String("associated_id", dnsPtr.AssociatedInstanceId),
				)
			}
		}
	}
	// ====================================================================

	tookSeconds := time.Since(start).Seconds()
	cm.Sc.Logger.Info("同步 DNS 结果打印",
		zap.Int("远端抓取总数", len(remote)),
		zap.Int("本地数据库总数", len(local)),
		zap.Int("toAddNum", len(toAdd)),
		zap.Int("toModNum", len(toMod)),
		zap.Int("toDelNum", len(toDel)),
		zap.Int("suAddNum", suAddNum),
		zap.Int("suModNum", suModNum),
		zap.Int("suDelNum", suDelNum),
		zap.Int("强行补偿关联数", compensationNum),
		zap.Float64("timeTook", tookSeconds),
	)
}

// associateDnsWithAsset 增强版：将 DNS 记录全方位关联到现有的 ECS/ELB/RDS 资产
func (cm *CronManager) associateDnsWithAsset(dns *models.ResourceDns) {
	if dns.Value == "" {
		return
	}

	// ====== 1. 处理 A 记录 (IP地址) ======
	if dns.Type == "A" {
		// 1.1 先去 ECS 里找 (涵盖 ECS 的公网/私网 IP)
		ecs, err := models.GetResourceEcsByIp(dns.Value)
		if err == nil && ecs != nil {
			dns.AssociatedInstanceId = ecs.InstanceId
			dns.EcsInstanceId = ecs.InstanceId // 兼容旧字段
			return
		}

		// 1.2 如果 ECS 没找到，去 ELB 找 (涵盖内部 ELB 的私网 VIP)
		elb, err := models.GetResourceElbByIp(dns.Value)
		if err == nil && elb != nil {
			dns.AssociatedInstanceId = elb.LoadBalancerId
			return
		}

		// 1.3 如果 ELB 也没找到，去 RDS 找 (涵盖数据库直接通过 IP 解析的情况)
		rds, err := models.GetResourceRdsByHostOrIp(dns.Value)
		if err == nil && rds != nil {
			dns.AssociatedInstanceId = rds.DBInstanceId
			return
		}
	}

	// ====== 2. 处理 CNAME 记录 (域名别名) ======
	if dns.Type == "CNAME" {
		// 2.1 去 ELB 里找 dns_name
		elb, err := models.GetResourceElbByDnsName(dns.Value)
		if err == nil && elb != nil {
			dns.AssociatedInstanceId = elb.LoadBalancerId
			return
		}

		// 2.2 去 RDS 里找 host 连接地址 (公有云 RDS 绝大多数提供的是 CNAME 域名)
		rds, err := models.GetResourceRdsByHostOrIp(dns.Value)
		if err == nil && rds != nil {
			dns.AssociatedInstanceId = rds.DBInstanceId
			return
		}
	}
}
