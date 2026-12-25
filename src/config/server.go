package config

import (
	"os"
	"time"

	"go.uber.org/zap"
	"gopkg.in/yaml.v3"
	"gorm.io/driver/mysql"
)

type ServerConfig struct {
	HttpAddr                        string               `yaml:"http_addr"`
	HttpRequestGlobalTimeoutSeconds int                  `yaml:"http_request_global_timeout_seconds"`
	MysqlC                          *mysql.Config        `yaml:"mysql"` //
	LogLevel                        string               `yaml:"log_level"`
	LogFilePath                     string               `yaml:"log_file_path"`
	SuperRoleName                   string               `yaml:"super_role_name"`
	PublicCloudSyncC                *PublicCloudSync     `yaml:"public_cloud_sync"`
	JWTC                            *JWT                 `yaml:"jwt"`
	WorkOrderAutoActionC            *WorkOrderAutoAction `yaml:"work_order_auto_action"`
	GrpcServerConfig                *GrpcServerConfig    `yaml:"grpc_server_config"`
	JobExec                         *ServerJobExec       `yaml:"job_exec"`
	K8sClusterC                     *K8sCluster          `yaml:"k8s_cluster"`
	MonitorComputeC                 *MonitorCompute      `yaml:"monitor_compute"`
	CicdC                           *CiCd                `yaml:"ci_cd"`
	Logger                          *zap.Logger          `yaml:"-"`
	Domain                          string               `yaml:"front_domain"`
	ImC                             *IMConfig            `yaml:"im"`
	AlertManagerApi                 string               `yaml:"alert_manager_api"`
	OIDC                            *KeycloakOIDC        `yaml:"oidc"`
	DingTalkSSOC                    *DingTalkSSOConfig   `yaml:"dingtalk_sso"`
	OSSC                            *OSSConfig           `yaml:"oss"`
	ArtifactC                       *ArtifactConfig      `yaml:"artifact"`
	//ArtifactoryC                    *ArtifactoryConfig   `yaml:"artifactory"`
	ArcheryC      *ArcheryConfig `yaml:"archery"`
	AIC           *AIConfig      `yaml:"ai"`
	EnableSwagger bool           `yaml:"enable_swagger"`
	// 监控主机下载 Prometheus、AlertManager 配置时要带的口令，不填则不校验
	ConfigDownloadToken string `yaml:"config_download_token"`
}

type DingTalkSSOConfig struct {
	Enable       bool   `yaml:"enable"`
	ClientID     string `yaml:"client_id"`     // AppKey
	ClientSecret string `yaml:"client_secret"` // AppSecret
	RedirectURI  string `yaml:"redirect_uri"`  // 前端回调地址
}

// ArcheryConfig SQL审核与变更平台配置
type ArcheryConfig struct {
	Enable   bool   `yaml:"enable"`
	BaseURL  string `yaml:"base_url"` // 如: https://archery.cathayquantum.net 或 http://192.168.50.100:9123
	Username string `yaml:"username"`
	Password string `yaml:"password"`
}

// AIConfig 外部大模型，用于分析构建失败原因。接口要兼容 OpenAI 的 /chat/completions
type AIConfig struct {
	Enable         bool     `yaml:"enable"`
	BaseURL        string   `yaml:"base_url"` // 如: https://api.example.com/v1
	APIKey         string   `yaml:"api_key"`
	Model          string   `yaml:"model"`
	Proxy          string   `yaml:"proxy"`           // http://、https://、socks5://、socks5h://，可带账号密码；不填则直连
	TimeoutSeconds int      `yaml:"timeout_seconds"` // 默认 60，最大 300
	Temperature    *float64 `yaml:"temperature"`     // 不填则不发送，用模型自己的默认值
	MaxInputChars  int      `yaml:"max_input_chars"` // 最多发送多少个字符的日志，默认 30000
	MaxTokens      int      `yaml:"max_tokens"`      // 模型最多输出多少 token，默认 4096
	MaskDomains    []string `yaml:"mask_domains"`    // 发送前要隐藏的内部域名，包括子域名
}

// ArtifactConfig 制品中心统一管理结构
type ArtifactConfig struct {
	Artifactory *ArtifactoryConfig `yaml:"artifactory"`
	Harbor      *HarborConfig      `yaml:"harbor"`
}

type ArtifactoryConfig struct {
	Enable   bool   `yaml:"enable"`
	BaseURL  string `yaml:"base_url"` // 如: http://artifactory.example.com/artifactory
	Username string `yaml:"username"`
	Password string `yaml:"password"`
}

// HarborConfig 容器镜像仓库
type HarborConfig struct {
	Enable   bool   `yaml:"enable"`
	BaseURL  string `yaml:"base_url"` // 如: https://harbor.cathayquantum.net
	Username string `yaml:"username"`
	Password string `yaml:"password"`
}

type OSSConfig struct {
	Enable     bool   `yaml:"enable"`
	Endpoint   string `yaml:"endpoint"`
	AccessKey  string `yaml:"access_key"`
	SecretKey  string `yaml:"secret_key"`
	UseSSL     bool   `yaml:"use_ssl"`
	BucketName string `yaml:"bucket_name"`
	UrlPrefix  string `yaml:"url_prefix"`
}

type KeycloakOIDC struct {
	Issuer       string `yaml:"issuer"`        // 如: http://keycloak.example.com/realms/master
	ClientID     string `yaml:"client_id"`     // 如: big-devops-platform
	ClientSecret string `yaml:"client_secret"` // 如果是 Confidential Client
	RedirectURL  string `yaml:"redirect_url"`  // 如: http://localhost:3100/#/oauth/callback
	Enable       bool   `yaml:"enable"`
}

type K8sCluster struct {
	Enable             bool `yaml:"enable"`
	RunIntervalSeconds int  `yaml:"run_interval_seconds"`
	ExecTimeoutSeconds int  `yaml:"execTimeoutSeconds"`
}
type CiCd struct {
	Enable             bool `yaml:"enable"`
	RunIntervalSeconds int  `yaml:"run_interval_seconds"`
	ExecTimeoutSeconds int  `yaml:"execTimeoutSeconds"`
}

type ServerJobExec struct {
	Enable             bool `yaml:"enable"`
	RunIntervalSeconds int  `yaml:"run_interval_seconds"`
}
type MonitorCompute struct {
	Enable             bool   `yaml:"enable"`
	RunIntervalSeconds int    `yaml:"run_interval_seconds"`
	ExecTimeoutSeconds int    `yaml:"exec_timeout_seconds"`
	HttpSdApi          string `yaml:"http_sd_api"`
	AlertWebhookAddr   string `yaml:"alert_web_hook_addr"`
}

type GrpcServerConfig struct {
	Addr string `yaml:"addr"`
}

type WorkOrderAutoAction struct {
	ServiceAccount           string `yaml:"service_account"` // 服务账号名称
	Enable                   bool   `yaml:"enable"`
	RunIntervalSeconds       int    `yaml:"run_interval_seconds"`
	BatchNum                 int    `yaml:"batch_num"`
	AutoTemplateNameBuyEcs   string `yaml:"auto_template_name_buy_ecs"`
	AutoTemplateNameRmEcs    string `yaml:"auto_template_name_rm_ecs"`
	AutoTemplateNamePipeline string `yaml:"auto_template_name_pipeline"`
}

type PublicCloudSync struct {
	RunIntervalSeconds int         `yaml:"run_interval_seconds"`
	Enable             bool        `yaml:"enable"`
	AliCloud           []*AliCloud `yaml:"ali_cloud"`
	AwsCloud           []*AwsCloud `yaml:"aws_cloud"`

	GodaddyDns *GodaddyDns `yaml:"godaddy_dns"`
	DynadotDns *DynadotDns `yaml:"dynadot_dns"`
}

type AliCloud struct {
	Enable          bool   `yaml:"enable"`
	AccountName     string `yaml:"account_name"`
	RegionId        string `yaml:"region_id"`
	AccessKeyId     string `yaml:"access_key_id"`
	AccessKeySecret string `yaml:"access_key_secret"`
}

// AwsCloud 👉 新增 AWS 的配置结构体
type AwsCloud struct {
	Enable          bool   `yaml:"enable"`
	AccountName     string `yaml:"account_name"`
	RegionId        string `yaml:"region_id"`
	AccessKeyId     string `yaml:"access_key_id"`
	SecretAccessKey string `yaml:"secret_access_key"` // 注意：AWS 习惯称之为 Secret Access Key
}

// 域名供应商
type GodaddyDns struct {
	Enable          bool     `yaml:"enable"`
	AccessKeyId     string   `yaml:"access_key_id"`
	AccessKeySecret string   `yaml:"access_key_secret"`
	Domains         []string `yaml:"domains"` // 支持多个域名同步
}

type DynadotDns struct {
	Enable  bool     `yaml:"enable"`
	ApiKey  string   `yaml:"api_key"`
	Domains []string `yaml:"domains"`
}

// LoadServer 根据io read 读取配置文件后的字符串解析yaml
func LoadServer(filename string) (*ServerConfig, error) {
	cfg := &ServerConfig{}
	content, err := os.ReadFile(filename)
	if err != nil {
		return nil, err
	}
	err = yaml.Unmarshal(content, cfg)
	if err != nil {
		return nil, err
	}
	exd, err := time.ParseDuration(cfg.JWTC.ExpiresTime)
	if err != nil {
		return nil, err
	}
	bud, err := time.ParseDuration(cfg.JWTC.BufferTime)
	if err != nil {
		return nil, err
	}
	cfg.JWTC.ExpiresDuration = exd
	cfg.JWTC.BufferDuration = bud
	return cfg, err
}

type JWT struct {
	SigningKey      string        `yaml:"signing_key" json:"signing_key"`   // 签名
	ExpiresTime     string        `yaml:"expires_time" json:"expires-time"` // 过期时间
	ExpiresDuration time.Duration `yaml:"-"`
	BufferTime      string        `yaml:"buffer_time" json:"buffer-time"` // 缓冲时间
	BufferDuration  time.Duration `yaml:"-"`                              // 缓冲时间
	Issuer          string        `yaml:"issuer" json:"issuer"`           // 签发者
}
