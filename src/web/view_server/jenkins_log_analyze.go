package view_server

import (
	"bufio"
	"io"
	"regexp"
	"strings"
)

// 构建失败分析：只用规则匹配，不调用模型。
// 日志先截取末尾并去掉敏感内容，再匹配常见错误；没有匹配到时返回最相关的一段日志。

const (
	analyzeMaxLines     = 20000           // 最多保留末尾多少行
	analyzeMaxBytes     = 8 * 1024 * 1024 // 最多保留末尾多少字节
	analyzeMaxLineBytes = 2000            // 单行最多保留多少字节
	analyzeExcerptLines = 20              // 没有匹配到规则时返回多少行
)

// BuildLogLine 一行日志，No 是在完整日志中的行号，从 1 开始
type BuildLogLine struct {
	No   int    `json:"no"`
	Text string `json:"text"`
	Hit  bool   `json:"hit"` // 命中规则的那一行
}

// BuildAnalysis 构建失败分析结果
type BuildAnalysis struct {
	BuildNumber int64          `json:"buildNumber"`
	Result      string         `json:"result"`
	Matched     bool           `json:"matched"` // 是否匹配到已知错误
	Stage       string         `json:"stage"`
	Category    string         `json:"category"`
	Title       string         `json:"title"`
	Owner       string         `json:"owner"`
	Suggestion  string         `json:"suggestion"`
	Retry       string         `json:"retry"`
	Evidence    []BuildLogLine `json:"evidence"`
	Truncated   bool           `json:"truncated"` // 日志太长，只分析了末尾
}

type buildLogRule struct {
	re         *regexp.Regexp
	category   string
	title      string
	owner      string
	suggestion string
	retry      string
}

const (
	retryNo    = "没用，要先处理问题"
	retryMaybe = "可能有用"
)

// 越靠前越优先：先写明确的根因，再写笼统的现象
var buildLogRules = []buildLogRule{
	{regexp.MustCompile(`(?i)no space left on device|disk quota exceeded`),
		"环境问题", "构建机磁盘已满", "运维", "清理构建机的工作目录、旧镜像和构建缓存后再构建", retryNo},
	{regexp.MustCompile(`java\.lang\.OutOfMemoryError|JavaScript heap out of memory|Reached heap limit|(?i:cannot allocate memory)|exit code 137\b`),
		"环境问题", "内存不足，或进程被强制结束", "运维", "调大构建进程的内存上限，或减少同时运行的构建", retryMaybe},
	{regexp.MustCompile(`ChannelClosedException|Unexpected termination of the channel|(?i:agent .*(?:is|was) (?:marked )?offline)|^Cannot contact \S+:`),
		"环境问题", "构建节点断开连接", "运维", "在 Jenkins 检查该节点是否在线、是否被重启", retryMaybe},
	{regexp.MustCompile(`Timeout has been exceeded|Cancelling nested steps due to timeout`),
		"环境问题", "构建超时", "开发 / 运维", "查看超时前停在哪一步；确实需要更长时间时再调大 timeout", retryMaybe},
	{regexp.MustCompile(`CredentialNotFoundException|(?i:could not find credentials)`),
		"配置问题", "Jenkins 中找不到凭证", "运维", "核对流水线里的凭证 ID 是否存在，任务所在目录能否使用它", retryNo},
	{regexp.MustCompile(`Authentication failed for|could not read Username|Permission denied \(publickey|HTTP Basic: Access denied`),
		"配置问题", "Git 或 SSH 认证失败", "运维", "检查凭证是否过期、密码是否修改过，以及账号有没有权限", retryNo},
	{regexp.MustCompile(`Couldn't find any revision to build|Remote branch .+ not found|(?i:couldn't find remote ref)|pathspec '.+' did not match`),
		"配置问题", "分支或标签不存在", "触发人", "核对构建时填写的分支名，确认代码已经推送", retryNo},
	{regexp.MustCompile(`WorkflowScript: \d+:|No such DSL method|groovy\.lang\.Missing|RejectedAccessException|Scripts not permitted to use`),
		"配置问题", "流水线脚本错误", "运维", "按报错位置检查 Pipeline 脚本、所需插件和脚本授权", retryNo},
	{regexp.MustCompile(`(?i)cannot connect to the docker daemon`),
		"环境问题", "连不上 Docker 服务", "运维", "检查构建节点的 Docker 是否运行，构建账号能否访问它", retryNo},
	{regexp.MustCompile(`(?i)pull access denied|manifest unknown|manifest for .+ not found`),
		"依赖问题", "拉取镜像失败：镜像不存在或没有权限", "开发 / 运维", "核对镜像名和标签，确认仓库登录有效", retryNo},
	{regexp.MustCompile(`(?i)denied: requested access|no basic auth credentials|unauthorized: |unauthorized to access repository`),
		"部署问题", "镜像仓库拒绝访问", "运维", "检查仓库登录账号、项目是否存在，以及是否有推送权限", retryNo},
	{regexp.MustCompile(`ERR_PNPM_OUTDATED_LOCKFILE|npm ci. can only install`),
		"代码问题", "依赖锁文件与 package.json 不一致", "提交人", "在本地重新安装依赖，并提交更新后的锁文件", retryNo},
	{regexp.MustCompile(`Could not (?:resolve dependencies|find artifact|transfer artifact)|Non-resolvable parent POM|ERR_PNPM_(?:FETCH|NO_MATCHING_VERSION|META_FETCH)|npm (?:ERR!|error) (?:code )?(?:E404|ETARGET|ERESOLVE|ENOTFOUND|ECONNRESET|ETIMEDOUT)|unknown revision|no matching versions for query`),
		"依赖问题", "依赖下载或解析失败", "开发 / 运维", "核对依赖的名称和版本，并确认私服能访问、包已经发布", retryMaybe},
	{regexp.MustCompile(`\.(?:java|kt):\[\d+,\d+\]|\berror TS\d+:|\.go:\d+:\d+: `),
		"代码问题", "代码编译失败", "提交人", "按日志里的文件和行号修改；检查是否漏提交了文件", retryNo},
	{regexp.MustCompile(`COMPILATION ERROR|cannot find symbol|(?i:failed to compile)|RollupError|\bSyntaxError:`),
		"代码问题", "代码编译失败", "提交人", "查看附近日志里的文件和行号；检查是否漏提交了文件", retryNo},
	{regexp.MustCompile(`Tests run:.*(?:Failures|Errors): [1-9]|There are test failures|^\s*--- FAIL:|Test (?:Suites|Files):?\s.*\d+ failed`),
		"代码问题", "单元测试没有通过", "提交人", "在本地运行失败的用例，确认是代码问题还是用例需要更新", retryNo},
	{regexp.MustCompile(`ImagePullBackOff|ErrImagePull|CrashLoopBackOff|exceeded its progress deadline|timed out waiting for the condition`),
		"部署问题", "新版本 Pod 没有正常启动", "运维 / 开发", "查看 Pod 事件和容器日志，确认镜像、配置和健康检查", retryNo},
	{regexp.MustCompile(`Error from server|error validating|UPGRADE FAILED|INSTALLATION FAILED`),
		"部署问题", "Kubernetes 拒绝了这次部署", "运维", "按报错检查部署文件、命名空间和账号权限", retryNo},
	{regexp.MustCompile(`(?i)could not resolve host|connection refused|connection timed out|i/o timeout|no route to host|connection reset by peer|host key verification failed`),
		"环境问题", "网络连接失败", "运维", "从构建节点检查目标地址、端口和 DNS 是否可用", retryMaybe},
	{regexp.MustCompile(`(?i): (?:command )?not found\s*$|exit code 127\b`),
		"环境问题", "构建环境缺少命令", "运维", "在构建节点或构建镜像中安装该命令，或检查 PATH", retryNo},
	{regexp.MustCompile(`(?i)no such file or directory|COPY failed`),
		"配置问题", "找不到文件或目录", "开发 / 运维", "核对路径和工作目录，确认前面的步骤已经生成该文件", retryNo},
}

var (
	pipelineStageStart = regexp.MustCompile(`^\[Pipeline\] \{ \((.+)\)\s*$`)
	pipelineStageEnd   = regexp.MustCompile(`^\[Pipeline\] // stage\s*$`)
	// 执行的命令本身和警告不算错误
	ignoredLogLine = regexp.MustCompile(`(?i)^\s*(?:\++ |\[Pipeline\]|\[?warn(?:ing)?\b|npm warn)`)
	errorLogLine   = regexp.MustCompile(`(?i)\b(?:error|fatal|exception|failed|failure|denied)\b`)
)

// readLogTail 逐行读取，只保留末尾部分。firstNo 是保留的第一行在完整日志里的行号
func readLogTail(r io.Reader, maxLines, maxBytes int) (lines []string, firstNo int, err error) {
	reader := bufio.NewReaderSize(r, 64*1024)
	size, dropped := 0, 0
	var buf []byte
	for {
		part, isPrefix, readErr := reader.ReadLine()
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return nil, 0, readErr
		}
		if room := analyzeMaxLineBytes - len(buf); room > 0 {
			buf = append(buf, part[:min(room, len(part))]...)
		}
		if isPrefix {
			continue
		}
		lines = append(lines, strings.ToValidUTF8(string(buf), ""))
		size += len(buf)
		buf = buf[:0]
		for len(lines) > maxLines || size > maxBytes {
			size -= len(lines[0])
			lines[0] = ""
			lines = lines[1:]
			dropped++
		}
	}
	return lines, dropped + 1, nil
}

// analyzeBuildLog 找出失败原因。failedStage 是 Jenkins 返回的失败阶段，可以为空
func analyzeBuildLog(raw []string, firstNo int, failedStage string) *BuildAnalysis {
	lines := make([]string, len(raw))
	stages := make([]string, len(raw))
	var stack []string
	var redactor logRedactor
	inStage := false
	for i, line := range raw {
		line = unhandledAnsiRegex.ReplaceAllString(stripJenkinsAnnotations(line), "")
		if m := pipelineStageStart.FindStringSubmatch(line); m != nil && !strings.HasPrefix(m[1], "Branch: ") {
			stack = append(stack, m[1])
		} else if pipelineStageEnd.MatchString(line) && len(stack) > 0 {
			stack = stack[:len(stack)-1]
		}
		if len(stack) > 0 {
			stages[i] = stack[len(stack)-1]
		}
		inStage = inStage || (failedStage != "" && stages[i] == failedStage)
		lines[i] = redactor.redact(line)
	}

	// 先在失败阶段里找，其他阶段的报错可能已被忽略；找不到再看全部日志
	find := func(onlyStage bool) (int, *buildLogRule) {
		hit, best := -1, len(buildLogRules)
		for i, line := range lines {
			if (onlyStage && stages[i] != failedStage) || ignoredLogLine.MatchString(line) {
				continue
			}
			for r := 0; r < best; r++ {
				if buildLogRules[r].re.MatchString(line) {
					hit, best = i, r
					break
				}
			}
		}
		if hit < 0 {
			return -1, nil
		}
		return hit, &buildLogRules[best]
	}

	res := &BuildAnalysis{Stage: failedStage, Truncated: firstNo > 1, Evidence: []BuildLogLine{}}
	hit, rule := -1, (*buildLogRule)(nil)
	if inStage {
		hit, rule = find(true)
	}
	if rule == nil {
		hit, rule = find(false)
	}
	from, to := 0, 0
	if rule != nil {
		res.Matched = true
		res.Category, res.Title, res.Owner = rule.category, rule.title, rule.owner
		res.Suggestion, res.Retry = rule.suggestion, rule.retry
		if res.Stage == "" {
			res.Stage = stages[hit]
		}
		from, to = max(hit-2, 0), min(hit+4, len(lines))
	} else {
		// 取失败阶段里最后一处报错附近的日志
		last, lastErr := -1, -1
		for i, line := range lines {
			if (inStage && stages[i] != failedStage) || strings.TrimSpace(line) == "" || strings.HasPrefix(line, "[Pipeline]") {
				continue
			}
			last = i
			if errorLogLine.MatchString(line) && !ignoredLogLine.MatchString(line) {
				lastErr = i
			}
		}
		if lastErr >= 0 {
			last = min(lastErr+4, last)
		}
		from, to = max(last+1-analyzeExcerptLines, 0), last+1
	}
	for i := from; i < to; i++ {
		res.Evidence = append(res.Evidence, BuildLogLine{No: firstNo + i, Text: lines[i], Hit: i == hit})
	}
	return res
}
