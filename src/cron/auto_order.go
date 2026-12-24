package cron

import (
	"bigdevops/src/common"
	"bigdevops/src/models"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/gammazero/workerpool"
	"go.uber.org/zap"
	"k8s.io/apimachinery/pkg/util/wait"
)

// AuthOrderManager 启动定时扫描任务
func (cm *CronManager) AuthOrderManager(ctx context.Context) error {
	go wait.UntilWithContext(ctx, cm.RunAutoOrder, time.Duration(cm.Sc.WorkOrderAutoActionC.RunIntervalSeconds)*time.Second)
	<-ctx.Done()
	cm.Sc.Logger.Info("AuthManager收到其他任务退出信号")
	return nil
}

// RunAutoOrder 扫描待执行工单
func (cm *CronManager) RunAutoOrder(ctx context.Context) {
	start := time.Now()
	serviceAccountName := cm.Sc.WorkOrderAutoActionC.ServiceAccount
	if serviceAccountName == "" {
		cm.Sc.Logger.Error("自动执行账号没有配置，退出工单执行")
		return
	}

	// 使用精准的节点名称匹配查询
	pendingOrders, count, err := models.GetWorkOrderInstanceByStatusAndCurrentNode(common.WORKORDER_INSTANCE_PENDING_ACTION, serviceAccountName)
	if err != nil {
		cm.Sc.Logger.Error("[工单自动执行]扫描数据库中待执行的工单失败", zap.Error(err))
		return
	}

	cm.Sc.Logger.Info("[工单自动执行]扫描到待执行工单", zap.Int64("总数", count))
	if count == 0 {
		return
	}

	wp := workerpool.New(cm.Sc.WorkOrderAutoActionC.BatchNum)
	for _, pendingOrder := range pendingOrders {
		pendingOrder := pendingOrder // 防止闭包变量逃逸
		wp.Submit(func() {
			cm.RunAutoOrderOne(pendingOrder)
		})
	}
	wp.StopWait()

	tookSeconds := time.Since(start).Seconds()
	cm.Sc.Logger.Info("[工单自动执行]本轮执行结束",
		zap.Float64("执行耗时(秒)", tookSeconds),
		zap.Int64("执行总数", count),
	)
}

func (cm *CronManager) RunAutoOrderOne(pendingOrder *models.WorkOrderInstance) {
	cm.Sc.Logger.Info("[工单自动执行] ⚡ 开始处理单条", zap.String("标题", pendingOrder.Title))
	pendingOrder.FillFrontAllData()

	template := pendingOrder.Template
	// 补全 nil 模板
	if template == nil {
		dbTemplate, err := models.GetWorkOrderTemplateById(int(pendingOrder.TemplateId))
		if err == nil {
			template = dbTemplate
			pendingOrder.Template = dbTemplate
		} else {
			cm.Sc.Logger.Error("[工单自动执行] ❌ 数据库查不到对应模板，中止", zap.Uint("TID", pendingOrder.TemplateId))
			return
		}
	}

	switch template.Name {
	case cm.Sc.WorkOrderAutoActionC.AutoTemplateNameBuyEcs:
		cm.RunAutoOrderOneByEcs(pendingOrder)
	case cm.Sc.WorkOrderAutoActionC.AutoTemplateNamePipeline:
		cm.RunAutoOrderOnePipeline(pendingOrder)
	default:
		// 兜底兼容：若配置文件未配置 auto_template_name_pipeline，则匹配默认名称
		if cm.Sc.WorkOrderAutoActionC.AutoTemplateNamePipeline == "" && (strings.Contains(template.Name, "流水线开通申请") || template.Name == "流水线开通申请") {
			cm.RunAutoOrderOnePipeline(pendingOrder)
		} else {
			cm.Sc.Logger.Warn("[工单自动执行] ⚠️ 模板名未匹配，跳过", zap.String("模板名", template.Name))
		}
	}
}

// pipelineOrderTimeout 审批通过后会立即开始创建流水线，超过这个时间还没有结果，说明执行中断了
const pipelineOrderTimeout = 10 * time.Minute

// RunAutoOrderOnePipeline 处理没有执行完的流水线开通工单。
// 创建流水线由审批接口触发，这里不重复创建，只把中断的工单标记为失败
func (cm *CronManager) RunAutoOrderOnePipeline(pendingOrder *models.WorkOrderInstance) {
	if time.Since(pendingOrder.UpdatedAt) < pipelineOrderTimeout {
		return
	}
	cm.finishAutoAction(pendingOrder, false, "创建流水线时中断，没有执行完成。请先到服务基线确认是否已创建，再重新提交工单")
}

// RunAutoOrderOneByEcs 处理虚拟机购买工单。还没有接入云厂商的购买接口，不能自动执行
func (cm *CronManager) RunAutoOrderOneByEcs(pendingOrder *models.WorkOrderInstance) {
	cm.finishAutoAction(pendingOrder, false, "系统还没有接入云厂商的购买接口，没有创建虚拟机，请联系运维人工处理")
}

// finishAutoAction 记录执行结果并结束工单，失败的工单不会自动重试
func (cm *CronManager) finishAutoAction(order *models.WorkOrderInstance, isSuccess bool, output string) {
	var flowNodes []map[string]interface{}
	_ = json.Unmarshal([]byte(order.ActualFlowData), &flowNodes)

	for i, node := range flowNodes {
		if node["actualUser"] == "" && (node["type"] == "执行节点" || strings.Contains(fmt.Sprintf("%v", node["type"]), "执行")) {
			flowNodes[i]["actualUser"] = cm.Sc.WorkOrderAutoActionC.ServiceAccount
			flowNodes[i]["outPut"] = output
			flowNodes[i]["isPassOrIsSuccess"] = isSuccess
			flowNodes[i]["endTime"] = time.Now().Format("2006-01-02 15:04:05")
			break
		}
	}

	newFlowData, _ := json.Marshal(flowNodes)
	order.ActualFlowData = string(newFlowData)
	order.CurrentFlowNode = ""

	if isSuccess {
		order.Status = common.WORKORDER_INSTANCE_FINISHED
	} else {
		order.Status = common.WORKORDER_INSTANCE_APPROVAL_REJECT
	}

	// 用 map 更新，结构体更新会跳过空字符串，当前节点清不掉。
	// 只更新仍在等待执行的工单，避免覆盖刚写入的结果
	err := models.Db.Model(&models.WorkOrderInstance{}).
		Where("id = ? AND status = ?", order.ID, common.WORKORDER_INSTANCE_PENDING_ACTION).
		Updates(map[string]interface{}{
			"status":            order.Status,
			"current_flow_node": order.CurrentFlowNode,
			"actual_flow_data":  order.ActualFlowData,
		}).Error
	if err != nil {
		cm.Sc.Logger.Error("自动执行后更新数据库状态失败", zap.Error(err))
	} else {
		cm.Sc.Logger.Info("🤖 自动执行工单已收尾", zap.String("标题", order.Title), zap.Bool("成功", isSuccess))
	}
}
