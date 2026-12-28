package models

import (
	"testing"
	"time"
)

func TestHashCoversSyncedFields(t *testing.T) {
	at := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	later := at.AddDate(1, 0, 0)

	ecs := ResourceEcs{InstanceId: "i", ExpiredTime: &at}
	for name, change := range map[string]func(*ResourceEcs){
		"标签":   func(e *ResourceEcs) { e.Tags = StringArray{"env=prod"} },
		"到期时间": func(e *ResourceEcs) { e.ExpiredTime = &later },
	} {
		e := ecs
		if change(&e); e.GenHash() == ecs.GenHash() {
			t.Errorf("ECS 的%s变化后应触发更新", name)
		}
	}

	rds := ResourceRds{DBInstanceId: "r", ExpiredTime: &at}
	for name, change := range map[string]func(*ResourceRds){
		"名称":   func(r *ResourceRds) { r.Name = "new" },
		"地址":   func(r *ResourceRds) { r.Host = "new" },
		"端口":   func(r *ResourceRds) { r.Port = 3307 },
		"到期时间": func(r *ResourceRds) { r.ExpiredTime = &later },
	} {
		r := rds
		if change(&r); r.GenHash() == rds.GenHash() {
			t.Errorf("RDS 的%s变化后应触发更新", name)
		}
	}

	// 同一时刻的不同时区不算变化
	local := at.In(time.FixedZone("CST", 8*3600))
	e := ecs
	if e.ExpiredTime = &local; e.GenHash() != ecs.GenHash() {
		t.Error("时区不同不应触发更新")
	}
}
