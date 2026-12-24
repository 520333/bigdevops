package models

import (
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func TestLookupByIp(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	sqlDB.SetMaxOpenConns(1)
	if err := db.AutoMigrate(&ResourceEcs{}); err != nil {
		t.Fatal(err)
	}
	Db = db
	for id, ips := range map[string]StringArray{"ten": {"10.0.0.10"}, "two": {"192.168.0.1", "10.0.0.1"}, "json": {`["10.0.0.3","10.0.0.4"]`}} {
		o := &ResourceEcs{InstanceId: id, PrivateIpAddress: ips}
		o.Hash = id
		if err := db.Create(o).Error; err != nil {
			t.Fatal(err)
		}
	}
	for ip, want := range map[string]string{"10.0.0.1": "two", "192.168.0.1": "two", "10.0.0.10": "ten", "10.0.0.4": "json", "0.0.0.1": "", "10.0.0": ""} {
		o, err := GetResourceEcsByIp(ip)
		got := ""
		if err == nil && o != nil {
			got = o.InstanceId
		}
		if got != want {
			t.Errorf("%s 找到 %q，应为 %q", ip, got, want)
		}
	}
}
