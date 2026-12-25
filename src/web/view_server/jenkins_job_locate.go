package view_server

import (
	"bigdevops/src/models"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/bndr/gojenkins"
	"gorm.io/gorm"
)

var errJenkinsJobNotFound = errors.New("Jenkins 上没有找到这个任务")

func jenkinsJobBase(fullName string) string {
	return "/job/" + strings.Join(strings.Split(fullName, "/"), "/job/")
}

// jenkinsPathMissing 只有 Jenkins 明确返回 404 才算不存在，超时等情况返回错误
func jenkinsPathMissing(ctx context.Context, client *gojenkins.Jenkins, fullName string) (bool, error) {
	var out map[string]interface{}
	resp, err := client.Requester.GetJSON(ctx, jenkinsJobBase(fullName), &out, map[string]string{"tree": "name"})
	if resp != nil {
		return resp.StatusCode == http.StatusNotFound, nil
	}
	return false, err
}

// getJenkinsJobHelper 按目录和名称精确查找。找不到时返回 errJenkinsJobNotFound，
// 不会去其他目录找同名任务，否则会构建或删除别的项目的服务
func getJenkinsJobHelper(ctx context.Context, client *gojenkins.Jenkins, jobName string, folder ...string) (*gojenkins.Job, error) {
	parent := ""
	for _, f := range folder {
		if parent = strings.TrimSpace(f); parent != "" {
			break
		}
	}
	parent, name, fullName := parseFolderAndJobName(parent, jobName)
	if name == "" {
		return nil, errJenkinsJobNotFound
	}
	var parents []string
	if parent != "" {
		parents = strings.Split(parent, "/")
	}
	job, err := client.GetJob(ctx, name, parents...)
	if err != nil {
		if missing, mErr := jenkinsPathMissing(ctx, client, fullName); mErr == nil && missing {
			return nil, fmt.Errorf("%w: %s", errJenkinsJobNotFound, fullName)
		}
		return nil, err
	}
	if isJenkinsFolder(job.Raw.Class) {
		return nil, fmt.Errorf("%w: %s 是一个目录", errJenkinsJobNotFound, fullName)
	}
	return job, nil
}

// deleteJenkinsJobHelper 删除 Jenkins 任务，本来就不存在时视为成功
func deleteJenkinsJobHelper(ctx context.Context, client *gojenkins.Jenkins, jobName string, folder string) error {
	job, err := getJenkinsJobHelper(ctx, client, jobName, folder)
	if errors.Is(err, errJenkinsJobNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	_, delErr := job.Delete(ctx)
	if delErr == nil {
		return nil
	}
	// 删除后 Jenkins 会跳转到网页，客户端解析时会报错，以任务是否还在为准
	_, _, fullName := parseFolderAndJobName(folder, jobName)
	if missing, mErr := jenkinsPathMissing(ctx, client, fullName); mErr == nil && missing {
		return nil
	}
	return delErr
}

// findJenkinsJobRecord 按实例、目录、名称精确查找基线，目录为空表示根目录。
// 没有时返回 gorm.ErrRecordNotFound
func findJenkinsJobRecord(instanceID uint, jobName, folder string) (*models.JenkinsJob, error) {
	folder, name, fullName := parseFolderAndJobName(folder, jobName)
	var jobs []*models.JenkinsJob
	if err := models.Db.Where("instance_id = ? AND name IN ?", instanceID, []string{name, fullName}).Find(&jobs).Error; err != nil {
		return nil, err
	}
	for _, job := range jobs {
		if job.Name == name && job.ProjectName == folder {
			return job, nil
		}
	}
	return nil, gorm.ErrRecordNotFound
}

// createJenkinsFolders 逐级创建目录。已存在时 Jenkins 也会报错，所以不看结果，目录有问题时后面的操作会失败
func createJenkinsFolders(ctx context.Context, client *gojenkins.Jenkins, folder string) {
	if folder == "" {
		return
	}
	folders := strings.Split(folder, "/")
	for i, name := range folders {
		_, _ = client.CreateFolder(ctx, name, append([]string{}, folders[:i]...)...)
	}
}

func createJenkinsJobRemote(ctx context.Context, client *gojenkins.Jenkins, xmlConfig, name, folder string) error {
	var err error
	if folder == "" {
		_, err = client.CreateJob(ctx, xmlConfig, name)
	} else {
		createJenkinsFolders(ctx, client, folder)
		_, err = client.CreateJobInFolder(ctx, xmlConfig, name, strings.Split(folder, "/")...)
	}
	return err
}

func jenkinsJobURL(client *gojenkins.Jenkins, fullName string) string {
	return strings.TrimRight(client.Server, "/") + jenkinsJobBase(fullName) + "/"
}

// moveJobScript 改名或移动目录，构建历史会一起保留
func moveJobScript(oldFullName, newFolder, newName string) string {
	return fmt.Sprintf(`
import jenkins.model.Jenkins
import hudson.model.Items

def j = Jenkins.instance
def newFolder = %s
def newName = %s
def item = j.getItemByFullName(%s)
if (item == null) { println "ERROR:NOT_FOUND"; return }
if (item.isBuilding() || item.isInQueue()) { println "ERROR:BUILDING"; return }
def dest = newFolder.isEmpty() ? j : j.getItemByFullName(newFolder)
if (!(dest instanceof jenkins.model.ModifiableTopLevelItemGroup)) { println "ERROR:NO_FOLDER"; return }
def same = dest.getItem(newName)
if (same != null && !same.is(item)) { println "ERROR:EXISTS"; return }
def source = item.parent
def moving = source != dest
if (moving && dest.getItem(item.name) != null) { println "ERROR:EXISTS"; return }
try {
    Jenkins.checkGoodName(newName)
    if (moving) item = Items.move(item, dest)
    if (item.name != newName) item.renameTo(newName)
    println "MOVE_OK"
} catch (Throwable e) {
    if (moving && item.parent == dest) Items.move(item, source)
    println "ERROR:" + e.message
}
`, groovyString(newFolder), groovyString(newName), groovyString(oldFullName))
}

func moveJenkinsJob(ctx context.Context, inst *models.JenkinsInstance, oldFullName, newFolder, newName string) error {
	resp, err := executeJenkinsGroovy(ctx, inst, moveJobScript(oldFullName, newFolder, newName))
	if err != nil {
		return err
	}
	resp = strings.TrimSpace(resp)
	switch {
	case strings.HasPrefix(resp, "MOVE_OK"):
		return nil
	case strings.HasPrefix(resp, "ERROR:NOT_FOUND"):
		return errJenkinsJobNotFound
	case strings.HasPrefix(resp, "ERROR:BUILDING"):
		return errors.New("服务正在构建或排队，请结束后再改名或移动")
	case strings.HasPrefix(resp, "ERROR:NO_FOLDER"):
		return fmt.Errorf("Jenkins 上没有目录 %s，也没能自动创建", newFolder)
	case strings.HasPrefix(resp, "ERROR:EXISTS"):
		return errors.New("目标目录下已经有同名的任务")
	case strings.HasPrefix(resp, "ERROR:"):
		return errors.New(strings.TrimPrefix(resp, "ERROR:"))
	}
	if len(resp) > 200 {
		resp = resp[:200]
	}
	return fmt.Errorf("Jenkins 没有执行改名，请确认平台使用的账号是管理员: %s", resp)
}

// moveJenkinsJobAndRecord 先改 Jenkins，再马上改数据库，返回新位置的任务。数据库失败时把 Jenkins 改回去
func moveJenkinsJobAndRecord(ctx context.Context, client *gojenkins.Jenkins, record *models.JenkinsJob, oldFullName, newFolder, newName string) (*gojenkins.Job, error) {
	inst, err := models.GetJenkinsInstanceById(record.InstanceID)
	if err != nil {
		return nil, err
	}
	createJenkinsFolders(ctx, client, newFolder)
	if err := moveJenkinsJob(ctx, inst, oldFullName, newFolder, newName); err != nil {
		return nil, err
	}
	err = models.Db.Model(&models.JenkinsJob{}).Where("id = ?", record.ID).Updates(map[string]interface{}{
		"name": newName, "project_name": newFolder, "url": jenkinsJobURL(client, strings.Trim(newFolder+"/"+newName, "/")),
	}).Error
	if err != nil {
		if backErr := moveJenkinsJob(ctx, inst, strings.Trim(newFolder+"/"+newName, "/"), record.ProjectName, record.Name); backErr != nil {
			return nil, fmt.Errorf("Jenkins 已改名，但保存基线失败: %v；恢复原名也失败: %v", err, backErr)
		}
		return nil, fmt.Errorf("保存基线失败，Jenkins 已恢复原名: %v", err)
	}
	return getJenkinsJobHelper(ctx, client, newName, newFolder)
}
