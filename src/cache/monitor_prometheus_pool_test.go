package cache

import (
	"bigdevops/src/common"
	"bigdevops/src/config"
	"bigdevops/src/models"
	"testing"

	"go.uber.org/zap"
)

func TestPrometheusPoolConfig(t *testing.T) {
	mc := NewMonitorCache(&config.ServerConfig{Logger: zap.NewNop()})
	pool := &models.MonitorPromScrapePool{Name: "p", SupperAlert: common.GORM_ENABLE_RES_YES, RemoteReadUrl: "localhost:9090",
		RemoteWriteUrl: "http://[bad", ExternalLabels: models.StringArray{"env=prod", "q=a=b", "坏 标签=1", "noequal"}}
	c := mc.GeneratePrometheusMainConfigYamlOnePool(pool)
	if len(c.RemoteWriteConfigs)+len(c.RemoteReadConfigs) != 0 {
		t.Error("错误的地址应跳过")
	}
	l := c.GlobalConfig.ExternalLabels
	if l.Len() != 2 || l.Get("env") != "prod" || l.Get("q") != "a=b" {
		t.Errorf("外部标签: %s", l)
	}
	pool.RemoteWriteUrl = " https://prom.example.com/api/v1/write "
	if c = mc.GeneratePrometheusMainConfigYamlOnePool(pool); len(c.RemoteWriteConfigs) != 1 {
		t.Error("正确的地址应生成配置")
	}
}
