package cron

import (
	"bigdevops/src/config"
	"bigdevops/src/models"
	"sync"
	"testing"

	"github.com/glebarez/sqlite"
	"go.uber.org/zap"
	"gorm.io/gorm"
)

func TestDnsSyncKeepsRecordsWhenFetchFails(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	sqlDB.SetMaxOpenConns(1)
	if err := db.AutoMigrate(&models.ResourceDns{}); err != nil {
		t.Fatal(err)
	}
	models.Db = db
	db.Create(&models.ResourceDns{Vendor: "godaddy", Domain: "example.com", Name: "www", Type: "A", Hash: "h"})
	cm := &CronManager{Sc: &config.ServerConfig{Logger: zap.NewNop()}}
	count := func() (n int64) { db.Model(&models.ResourceDns{}).Count(&n); return }
	local := map[string]string{"example.com-www-A": "h"}

	all := &sync.Map{}
	cm.markFetchFailed(all)
	if cm.RunSyncCloudResourceDnsToDb(all, local); count() != 1 {
		t.Error("拉取失败时删掉了本地记录")
	}
	if cm.RunSyncCloudResourceDnsToDb(&sync.Map{}, local); count() != 0 {
		t.Error("拉取成功时应删除已不存在的记录")
	}
}
