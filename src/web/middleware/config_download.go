package middleware

import (
	"bigdevops/src/common"
	"bigdevops/src/config"
	"crypto/subtle"
	"net/http"
	"sync"

	"github.com/gin-gonic/gin"
)

var warnNoDownloadToken sync.Once

// ConfigDownloadToken 校验下载监控配置的口令，配置里有抓取用的 token。
// 没有设置口令时放行，已部署的拉取脚本才不会失效
func ConfigDownloadToken() gin.HandlerFunc {
	return func(c *gin.Context) {
		sc := c.MustGet(common.GIN_CTX_CONFIG_CONFIG).(*config.ServerConfig)
		if sc.ConfigDownloadToken == "" {
			warnNoDownloadToken.Do(func() {
				sc.Logger.Warn("没有设置 config_download_token，监控配置无需登录就能下载")
			})
			return
		}
		if subtle.ConstantTimeCompare([]byte(c.GetHeader("X-Download-Token")), []byte(sc.ConfigDownloadToken)) != 1 {
			// 不能返回内容：拉取脚本会把任何非空内容写进配置文件
			c.AbortWithStatus(http.StatusForbidden)
		}
	}
}
