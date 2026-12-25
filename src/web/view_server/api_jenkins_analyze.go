package view_server

import (
	"bigdevops/src/common"
	"bigdevops/src/config"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/bndr/gojenkins"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// 从 Jenkins 读取日志的超时时间，调用模型的超时另算
const jenkinsAnalyzeTimeout = 30 * time.Second

// analyzeJenkinsBuild 用外部模型分析一次失败的构建，入口是 getJenkinsBuildLogs?view=analysis，
// 能看日志的人就能分析，不需要单独授权
func analyzeJenkinsBuild(c *gin.Context) {
	client, instanceID, ok := getJenkinsClientFromCtx(c)
	if !ok {
		return
	}
	jobName := c.Query("jobName")
	folder := c.DefaultQuery("folder", c.Query("projectName"))
	buildNum, _ := strconv.ParseInt(c.Query("buildNumber"), 10, 64)
	if jobName == "" || buildNum <= 0 {
		common.ReqBadFailWithMessage("缺少任务名称或构建号", c)
		return
	}
	if !requireJenkinsJob(c, instanceID, jobName, folder, false) {
		return
	}

	sc := c.MustGet(common.GIN_CTX_CONFIG_CONFIG).(*config.ServerConfig)
	fail := func(msg string, err error) {
		sc.Logger.Error("[Jenkins模块] 分析构建失败原因出错", zap.String("job", jobName), zap.Int64("build", buildNum), zap.Error(err))
		common.ReqBadFailWithMessage(msg, c)
	}
	aiCfg, err := checkAIConfig(sc.AIC)
	if err != nil {
		failAI(fail, err)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), jenkinsAnalyzeTimeout)
	defer cancel()
	job, err := getJenkinsJobHelper(ctx, client, jobName, folder)
	if err != nil {
		fail("在 Jenkins 中没有找到这个任务", err)
		return
	}
	build, err := getJenkinsBuildSafe(ctx, job, buildNum)
	if err != nil || build == nil {
		fail("没有找到这次构建，可能已被清理", err)
		return
	}
	if build.Raw.Building {
		common.ReqBadFailWithMessage("构建还没有结束，请结束后再分析", c)
		return
	}
	if build.GetResult() == "SUCCESS" {
		common.ReqBadFailWithMessage("这次构建是成功的，不需要分析", c)
		return
	}

	lines, firstNo, err := fetchBuildLogTail(ctx, client, build)
	if err != nil {
		fail("读取构建日志失败，请稍后重试", err)
		return
	}
	res, err := analyzeBuildLog(c.Request.Context(), aiCfg, lines, firstNo, failedJenkinsStage(ctx, client, build))
	if err != nil {
		failAI(fail, err)
		return
	}
	res.BuildNumber, res.Result = buildNum, build.GetResult()
	common.OkWithData(res, c)
}

func failAI(fail func(string, error), err error) {
	msg := "AI 分析失败，请稍后重试"
	var aiErr *aiError
	if errors.As(err, &aiErr) {
		msg = aiErr.msg
	}
	fail(msg, err)
}

// fetchBuildLogTail gojenkins 会把整份日志读进内存，这里边读边丢，只留末尾
func fetchBuildLogTail(ctx context.Context, client *gojenkins.Jenkins, build *gojenkins.Build) ([]string, int, error) {
	r, ok := client.Requester.(*gojenkins.Requester)
	if !ok {
		return nil, 0, fmt.Errorf("不支持的 Jenkins 客户端类型 %T", client.Requester)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.Base+strings.TrimRight(build.Base, "/")+"/consoleText", nil)
	if err != nil {
		return nil, 0, err
	}
	if r.BasicAuth != nil {
		req.SetBasicAuth(r.BasicAuth.Username, r.BasicAuth.Password)
	}
	httpClient := r.Client
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, 0, fmt.Errorf("Jenkins 返回 HTTP %d", resp.StatusCode)
	}
	return readLogTail(resp.Body, analyzeMaxLines, analyzeMaxBytes)
}

// failedJenkinsStage 第一个失败的阶段。它后面被跳过的阶段也可能标记为失败。取不到时返回空
func failedJenkinsStage(ctx context.Context, client *gojenkins.Jenkins, build *gojenkins.Build) string {
	var describe struct {
		Stages []struct {
			Name   string `json:"name"`
			Status string `json:"status"`
		} `json:"stages"`
	}
	resp, err := client.Requester.GetJSON(ctx, strings.TrimRight(build.Base, "/")+"/wfapi/describe", &describe, nil)
	if err != nil || resp.StatusCode != http.StatusOK {
		return ""
	}
	for _, stage := range describe.Stages {
		if stage.Status == "FAILED" {
			return stage.Name
		}
	}
	return ""
}
