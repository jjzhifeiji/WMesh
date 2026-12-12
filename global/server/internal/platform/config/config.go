// Package config 集中读取 WAN 进程的环境变量并做最基本校验；不含业务规则，也不连库。
package config

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
)

// Config 是 WAN 进程一次启动用到的全部外部配置。
type Config struct {
	HTTPAddr        string        // 监听地址
	MQTTAddr        string        // MQTT Broker 监听地址
	HTTPSAddr       string        // HTTPS 监听地址，配了证书才开
	MQTTSAddr       string        // MQTTS 监听地址，配了证书才开
	TLSCertFile     string        // 服务端证书 PEM 路径，和私钥成对配
	TLSKeyFile      string        // 服务端私钥 PEM 路径，和证书成对配
	TLS             *tls.Config   // 证书加载好的 TLS 配置；nil 表示只开明文
	TLSNotAfter     time.Time     // 服务端证书到期时刻，启动日志里给运维看
	DSN             string        // WAN 库连接串；只连 WAN 库，不连任何厂库
	WebDir          string        // 已构建管理端目录；空表示只提供 API
	AdminLogin      string        // 首次启动写入的唯一 WAN 管理员登录名；空则跳过引导
	AdminPassword   string        // 配套密码；只在进程内存里，不进日志
	AdminReset      bool          // 已有管理员时按环境变量覆盖密码；用完应关掉
	OpenDeploy      bool          // 免登录发布：不带会话也能发包、看发布列表、确认云端包和看进度；默认开，显式 false 才关
	OSS             OSS           // WAN 自己的对象存储，放平台级资产；与各厂 OSS 互不相通
	UpdateDir       string        // 确认后落 tar；本机 updater 来换 app
	ShutdownTimeout time.Duration // 优雅退出最长等待
}

// OSS 是 S3 兼容对象存储的接入参数；Endpoint 为空表示暂未接 OSS。
type OSS struct {
	Endpoint  string // S3 端点，如 http://oss:9000
	Bucket    string // WAN 默认桶
	AccessKey string // 访问密钥；只在进程内存里，不进日志
	SecretKey string // 访问密钥密码；只在进程内存里，不进日志
}

// Enabled 表示配置齐全、可以接对象存储。
func (o OSS) Enabled() bool { return o.Endpoint != "" }

// 本地开发默认连 server/docker-compose.yml 起的测试库；生产必须显式给 WMESH_DSN。
const devDSN = "postgres://wmesh:wmesh@127.0.0.1:55432/wmesh?sslmode=disable"

// Load 从 WMESH_* 环境变量装配配置；缺必填项直接报错，不带隐含默认密码上线。
func Load() (Config, error) {
	// 先按环境拼出一份，缺项用开发默认。
	c := Config{
		HTTPAddr:      envOr("WMESH_HTTP_ADDR", ":8080"),
		MQTTAddr:      envOr("WMESH_MQTT_ADDR", ":1883"),
		HTTPSAddr:     envOr("WMESH_HTTPS_ADDR", ":8443"),
		MQTTSAddr:     envOr("WMESH_MQTTS_ADDR", ":8883"),
		TLSCertFile:   strings.TrimSpace(os.Getenv("WMESH_TLS_CERT_FILE")),
		TLSKeyFile:    strings.TrimSpace(os.Getenv("WMESH_TLS_KEY_FILE")),
		DSN:           envOr("WMESH_DSN", devDSN),
		WebDir:        strings.TrimSpace(os.Getenv("WMESH_WEB_DIR")),
		AdminLogin:    strings.TrimSpace(os.Getenv("WMESH_ADMIN_LOGIN")),
		AdminPassword: os.Getenv("WMESH_ADMIN_PASSWORD"),
		AdminReset:    envBool("WMESH_ADMIN_RESET"),
		OpenDeploy:    !envOff("WMESH_OPEN_DEPLOY"),
		OSS: OSS{
			Endpoint:  strings.TrimRight(strings.TrimSpace(os.Getenv("WMESH_OSS_ENDPOINT")), "/"),
			Bucket:    strings.TrimSpace(os.Getenv("WMESH_OSS_BUCKET")),
			AccessKey: os.Getenv("WMESH_OSS_ACCESS_KEY"),
			SecretKey: os.Getenv("WMESH_OSS_SECRET_KEY"),
		},
		UpdateDir:       envOr("WMESH_UPDATE_DIR", "/var/lib/wmesh/update"),
		ShutdownTimeout: 10 * time.Second,
	}
	// 设了退出等待才覆盖默认时长。
	if v := os.Getenv("WMESH_SHUTDOWN_TIMEOUT"); v != "" {
		// 时长必须是合法的时间文本。
		d, err := time.ParseDuration(v)
		// 解析失败则整份配置作废。
		if err != nil {
			// 带上原值交回，方便改环境变量。
			return Config{}, fmt.Errorf("WMESH_SHUTDOWN_TIMEOUT: %w", err)
		}
		// 用解析出的时长替换默认等待。
		c.ShutdownTimeout = d
	}
	// 证书配齐就当场加载，配错不带着坏证书启动。
	tlsErr := c.loadTLS()
	// 拼完再做半配置检查，和证书错误一起交回。
	return c, errors.Join(c.validate(), tlsErr)
}

// loadTLS 证书和私钥都配时加载成 TLS 配置；都不配只开明文，只配一项算半配置。
func (c *Config) loadTLS() error {
	// 两项都没配就只开明文，开发默认如此。
	if c.TLSCertFile == "" && c.TLSKeyFile == "" {
		return nil
	}
	// 只配一项是半配置，开不了 TLS 也不该悄悄退回明文。
	if c.TLSCertFile == "" || c.TLSKeyFile == "" {
		// 写明两项要一起配。
		return errors.New("WMESH_TLS_CERT_FILE and WMESH_TLS_KEY_FILE must be set together")
	}
	// 读证书和私钥，文件缺失或不配对都在这里报。
	cert, err := tls.LoadX509KeyPair(c.TLSCertFile, c.TLSKeyFile)
	// 读不到或不配对就拒绝启动，带上原因方便改。
	if err != nil {
		// 带上原因交回，方便对照文件和挂载。
		return fmt.Errorf("WMESH_TLS_CERT_FILE/WMESH_TLS_KEY_FILE: %w", err)
	}
	// 解出叶子证书，取到期时间给启动日志用。
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	// 叶子解不开说明证书坏了，不能上线。
	if err != nil {
		// 带上原因交回，证书要重新生成。
		return fmt.Errorf("WMESH_TLS_CERT_FILE: %w", err)
	}
	// 至少 TLS1.2，老协议不再放行。
	c.TLS = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert}}
	// 记下到期时间，运维能在日志里看到何时要换。
	c.TLSNotAfter = leaf.NotAfter
	return nil
}

// validate 半配置直接拒绝，避免带空密码上线。
func (c Config) validate() error {
	// 先攒下所有半配置，一次交回。
	var errs []error
	// 写了登录名就必须配密码。
	if c.AdminLogin != "" && c.AdminPassword == "" {
		// 记下缺密码，避免空密码上线。
		errs = append(errs, errors.New("WMESH_ADMIN_PASSWORD is required with WMESH_ADMIN_LOGIN"))
	}
	// 要求覆盖密码时，登录名和密码都得有。
	if c.AdminReset && (c.AdminLogin == "" || c.AdminPassword == "") {
		// 记下缺项，避免覆盖成空。
		errs = append(errs, errors.New("WMESH_ADMIN_LOGIN and WMESH_ADMIN_PASSWORD are required with WMESH_ADMIN_RESET"))
	}
	// 给了页面目录就要确认它是目录。
	if c.WebDir != "" {
		// 不存在或不是目录都不能当页面根。
		if st, err := os.Stat(c.WebDir); err != nil || !st.IsDir() {
			// 记下路径，方便改环境变量。
			errs = append(errs, fmt.Errorf("WMESH_WEB_DIR %q is not a directory", c.WebDir))
		}
	}
	// 接了 OSS 就必须给全桶和密钥，半配置比不配更难排查。
	if c.OSS.Enabled() && (c.OSS.Bucket == "" || c.OSS.AccessKey == "" || c.OSS.SecretKey == "") {
		// 记下缺的桶或密钥。
		errs = append(errs, errors.New("WMESH_OSS_BUCKET, WMESH_OSS_ACCESS_KEY and WMESH_OSS_SECRET_KEY are required with WMESH_OSS_ENDPOINT"))
	}
	// 没有半配置就交回空错误。
	return errors.Join(errs...)
}

// envOr 空则用开发默认。
func envOr(key, def string) string {
	// 去空白后还有字才算设过。
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

// envOff 只有显式写了否才算关：OTA 只换镜像不换 compose，没设的开关要按默认开。
func envOff(key string) bool {
	// 去掉空白再比，只认这几种否。
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
	// 这三种写法当关。
	case "0", "false", "no":
		return true
	// 其余含没设都当开。
	default:
		return false
	}
}

// envBool 把常见真值收成布尔。
func envBool(key string) bool {
	// 去掉空白再比，认不出就当否。
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
	// 这三种写法都当是。
	case "1", "true", "yes":
		return true
	// 其余含没设都当否。
	default:
		return false
	}
}
