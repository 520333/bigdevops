package cron

import (
	"bigdevops/src/config"
	"bigdevops/src/models"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"go.uber.org/zap"
	"gorm.io/gorm"
)

func newCloudTestManager(t *testing.T, c *config.PublicCloudSync) (*CronManager, *gorm.DB) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	sqlDB.SetMaxOpenConns(1)
	db.Exec("PRAGMA foreign_keys = ON")
	if err := db.AutoMigrate(&models.StreeNode{}, &models.ResourceDns{}, &models.ResourceEcs{}, &models.ResourceElb{}, &models.ResourceRds{}); err != nil {
		t.Fatal(err)
	}
	models.Db = db
	return &CronManager{Sc: &config.ServerConfig{Logger: zap.NewNop(), PublicCloudSyncC: c}}, db
}

func dnsRecord(domain, name, recordType, value string, ttl int) *models.ResourceDns {
	d := &models.ResourceDns{Vendor: "godaddy", Domain: domain, Name: name, Type: recordType, Value: value, TTL: ttl}
	d.Hash = d.GenHash()
	return d
}

func dnsSet(records ...*models.ResourceDns) *sync.Map {
	all := &sync.Map{}
	for _, d := range records {
		all.Store(d.Key(), d)
	}
	return all
}

func dnsValues(db *gorm.DB) string {
	var list []models.ResourceDns
	db.Find(&list)
	var values []string
	for _, d := range list {
		values = append(values, d.Name+"="+d.Value)
	}
	sort.Strings(values)
	return strings.Join(values, ",")
}

func TestDnsSyncDelete(t *testing.T) {
	godaddy := &config.GodaddyDns{Enable: true}
	cm, db := newCloudTestManager(t, &config.PublicCloudSync{GodaddyDns: godaddy})
	node := &models.StreeNode{Title: "n"}
	db.Create(node)
	// 域名和主机记录都带 "-"，并且绑定了服务树
	d := dnsRecord("my-site.com", "api-test", "A", "1.1.1.1", 600)
	d.BindNodes = []*models.StreeNode{node}
	if err := db.Create(d).Error; err != nil {
		t.Fatal(err)
	}
	check := func(want, msg string) {
		t.Helper()
		if got := dnsValues(db); got != want {
			t.Errorf("%s：得到 %q，应为 %q", msg, got, want)
		}
	}

	failed := &sync.Map{}
	cm.markFetchFailed(failed)
	cm.RunSyncCloudResourceDnsToDb(failed)
	check("api-test=1.1.1.1", "拉取失败时不能删除")

	godaddy.Enable = false
	cm.RunSyncCloudResourceDnsToDb(dnsSet())
	check("api-test=1.1.1.1", "停用同步后不能删除")

	godaddy.Enable, godaddy.Domains = true, []string{"other.com"}
	cm.RunSyncCloudResourceDnsToDb(dnsSet())
	check("api-test=1.1.1.1", "没有同步的域名不能删除")

	godaddy.Domains = []string{"my-site.com"}
	cm.RunSyncCloudResourceDnsToDb(dnsSet())
	check("", "带 - 的记录应能删除")
	var binds int64
	db.Table("resource_stree_bind_dnss").Count(&binds)
	if binds != 0 {
		t.Error("删除记录后应解除绑定")
	}
}

func TestDnsSyncSameNameRecords(t *testing.T) {
	cm, db := newCloudTestManager(t, &config.PublicCloudSync{GodaddyDns: &config.GodaddyDns{Enable: true}})
	node := &models.StreeNode{Title: "n"}
	db.Create(node)
	old := dnsRecord("a.com", "www", "A", "1.1.1.1", 600)
	old.BindNodes = []*models.StreeNode{node}
	db.Create(old)

	cm.RunSyncCloudResourceDnsToDb(dnsSet(dnsRecord("a.com", "www", "A", "1.1.1.1", 600), dnsRecord("a.com", "www", "A", "2.2.2.2", 600)))
	if got := dnsValues(db); got != "www=1.1.1.1,www=2.2.2.2" {
		t.Fatalf("同名记录应全部保留，得到 %q", got)
	}

	// 1.1.1.1 改成 3.3.3.3，2.2.2.2 只改 TTL
	cm.RunSyncCloudResourceDnsToDb(dnsSet(dnsRecord("a.com", "www", "A", "3.3.3.3", 600), dnsRecord("a.com", "www", "A", "2.2.2.2", 60)))
	if got := dnsValues(db); got != "www=2.2.2.2,www=3.3.3.3" {
		t.Fatalf("得到 %q", got)
	}
	changed, err := models.GetResourceDnsById("1")
	if err != nil || changed.Value != "3.3.3.3" || len(changed.BindNodes) != 1 || changed.CreatedAt.IsZero() {
		t.Errorf("修改记录值应沿用原记录和绑定：%+v %v", changed, err)
	}
	var second models.ResourceDns
	db.Where("value = ?", "2.2.2.2").First(&second)
	if second.TTL != 60 {
		t.Errorf("TTL 应更新为 60，得到 %d", second.TTL)
	}

	cm.RunSyncCloudResourceDnsToDb(dnsSet(dnsRecord("a.com", "www", "A", "2.2.2.2", 60)))
	if got := dnsValues(db); got != "www=2.2.2.2" {
		t.Errorf("应只删除云上没有的那条，得到 %q", got)
	}
}

func TestAccountSynced(t *testing.T) {
	c := &config.PublicCloudSync{
		AliCloud: []*config.AliCloud{{Enable: true, AccountName: "海淘", RegionId: "us-west-1"}},
		AwsCloud: []*config.AwsCloud{
			{Enable: true, AccountName: "东京", RegionId: "ap-northeast-1"},
			{Enable: false, AccountName: "东京", RegionId: "ap-east-1"},
			{Enable: false, AccountName: "停用", RegionId: "ap-east-1"},
		},
	}
	for _, x := range []struct {
		vendor, account, zone string
		want                  bool
	}{
		{"aws", "东京(623)", "ap-northeast-1c", true},
		{"aws", "东京(623)", "ap-east-1a", false}, // 地区停用
		{"aws", "东京(623)", "", false},           // 地区未知，而账号下有停用的地区
		{"aws", "停用(1)", "ap-east-1a", false},
		{"aws", "已从配置移除(1)", "ap-northeast-1a", false},
		{"aws", "东京二(1)", "ap-northeast-1a", false},
		{"aliyun", "海淘(171)", "us-west-1a", true},
		{"aliyun", "海淘(171)", "", true},
		{"aliyun", "东京(623)", "ap-northeast-1c", false},
	} {
		if got := accountSynced(c, models.ResourceCommon{Vendor: x.vendor, AccountName: x.account, ZoneId: x.zone}); got != x.want {
			t.Errorf("%+v 得到 %v", x, got)
		}
	}
	elb := &models.ResourceElb{LoadBalancerId: "arn:aws:elasticloadbalancing:ap-east-1:623:loadbalancer/app/x/1"}
	elb.Vendor, elb.AccountName = "aws", "东京(623)"
	if accountSynced(c, elb.CloudInfo()) {
		t.Error("应从 ARN 识别出停用的地区")
	}
}

func TestRetireAsset(t *testing.T) {
	aws := &config.AwsCloud{Enable: false, AccountName: "东京", RegionId: "ap-northeast-1"}
	cm, db := newCloudTestManager(t, &config.PublicCloudSync{AwsCloud: []*config.AwsCloud{aws}})
	node := &models.StreeNode{Title: "n"}
	db.Create(node)
	common := func(hash string) models.ResourceCommon {
		return models.ResourceCommon{Vendor: "aws", AccountName: "东京(623)", ZoneId: "ap-northeast-1c", Hash: hash}
	}
	host := func() *models.ResourceEcs {
		e := &models.ResourceEcs{InstanceId: "i-1", Status: "running", VmType: 1, PrivateIpAddress: models.StringArray{"10.0.0.1"}, ResourceCommon: common("h")}
		return e
	}
	first := host()
	first.BindNodes = []*models.StreeNode{node}
	if err := db.Create(first).Error; err != nil {
		t.Fatal(err)
	}
	retire := func() bool {
		t.Helper()
		e, err := models.GetResourceEcsByInstanceId("i-1")
		if err != nil {
			t.Fatal(err)
		}
		deleted, err := cm.retireAsset("i-1", e)
		if err != nil {
			t.Fatal(err)
		}
		return deleted
	}
	get := func() *models.ResourceEcs {
		e, err := models.GetResourceEcsByInstanceId("i-1")
		if err != nil {
			t.Fatal(err)
		}
		return e
	}

	if retire() || get().Status != "running" {
		t.Error("账号停用时不能改动主机")
	}
	aws.Enable = true
	if retire() || get().Status != models.ResourceStatusOffline || len(get().BindNodes) != 1 {
		t.Errorf("应标记下线并保留绑定：%+v", get())
	}
	if e, _ := models.GetResourceEcsByIp("10.0.0.1"); e != nil {
		t.Error("按 IP 关联时不应找到已下线的主机")
	}

	// IP 分给新主机后，心跳应匹配到新主机
	next := &models.ResourceEcs{InstanceId: "i-2", Status: "running", VmType: 1, PrivateIpAddress: models.StringArray{"10.0.0.1"}, ResourceCommon: common("h2")}
	db.Create(next)
	if e, err := models.GetResourceEcsBySnOrIP("sn", "10.0.0.1"); err != nil || e.InstanceId != "i-2" {
		t.Errorf("应优先匹配没有下线的主机：%+v %v", e, err)
	}

	// 重新出现时 hash 不同，会被当作更新
	hashes, _ := models.GetResourceEcsUidAndHash()
	if hashes["i-1"] == "h" {
		t.Error("下线后 hash 应改变")
	}
	if err := host().UpdateOne(); err != nil || get().Status != "running" || len(get().BindNodes) != 1 {
		t.Errorf("重新出现后应恢复：%+v %v", get(), err)
	}

	retire()
	db.Model(&models.ResourceEcs{}).Where("instance_id = ?", "i-1").UpdateColumn("updated_at", time.Now().AddDate(0, 0, -offlineKeepDays-1))
	if !retire() {
		t.Error("超过保留期应删除")
	}

	// 负载均衡和数据库走同样的流程
	lb := &models.ResourceElb{LoadBalancerId: "lb-1", ResourceCommon: common("h3")}
	rds := &models.ResourceRds{DBInstanceId: "db-1", ResourceCommon: common("h4")}
	db.Create(lb)
	db.Create(rds)
	for _, a := range []cloudAsset{lb, rds} {
		if deleted, err := cm.retireAsset("x", a); deleted || err != nil {
			t.Error(deleted, err)
		}
	}
	lb, _ = models.GetResourceLbByInstanceId("lb-1")
	rds, _ = models.GetResourceRdsByInstanceId("db-1")
	if lb.OfflineSince() == nil || rds.OfflineSince() == nil {
		t.Error("负载均衡和数据库应标记下线")
	}
}
