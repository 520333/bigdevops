package models

import (
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func TestJenkinsInstanceOrder(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	sqlDB.SetMaxOpenConns(1)
	if err := db.AutoMigrate(&JenkinsInstance{}); err != nil {
		t.Fatal(err)
	}
	Db = db
	for _, name := range []string{"first", "second"} {
		if err := (&JenkinsInstance{Name: name}).CreateOne(); err != nil {
			t.Fatal(err)
		}
	}
	list, err := GetJenkinsInstanceAll()
	if err != nil || len(list) != 2 || list[0].Name != "first" {
		t.Errorf("新增的实例应排在最后：%v %v", list, err)
	}
}
