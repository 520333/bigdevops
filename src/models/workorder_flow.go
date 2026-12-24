package models

import (
	"bigdevops/src/common"
	"encoding/json"
	"errors"
	"slices"
	"time"
)

var (
	ErrWorkOrderNotHandler = errors.New("当前节点不由你处理")
	ErrWorkOrderChanged    = errors.New("工单已被处理，请刷新后查看")
)

func (n WorkOrderFlowNode) isStart() bool {
	return n.Type == "Start" || n.Type == "起始节点" || n.Type == "开始节点"
}

// NextFlowStep 从 from 开始找下一个要处理的节点，返回工单状态和处理人。没有时返回已完成
func NextFlowStep(nodes []WorkOrderFlowNode, from int) (status, handler string) {
	for i := from; i < len(nodes); i++ {
		switch nodes[i].Type {
		case common.FLOW_TYPE_APPROVAL, "审批节点":
			return common.WORKORDER_INSTANCE_PENDINGAPPROVAL, nodes[i].DefineUserOrGroup
		case common.FLOW_TYPE_ACTION, "执行节点":
			return common.WORKORDER_INSTANCE_PENDING_ACTION, nodes[i].DefineUserOrGroup
		case "Stop", "结束节点":
			return common.WORKORDER_INSTANCE_FINISHED, ""
		}
	}
	return common.WORKORDER_INSTANCE_FINISHED, ""
}

// WorkOrderHandlerNames 流程节点里能代表这个用户的写法：用户名，或所属的角色名
func WorkOrderHandlerNames(user *SystemUser) []string {
	names := []string{"用户@" + user.Username, user.Username}
	for _, role := range user.Roles {
		if role != nil && role.RoleName != "" {
			names = append(names, "组@"+role.RoleName, role.RoleName)
		}
	}
	return names
}

// HandleCurrentNode 处理工单的当前节点。wantStatus 是工单此时应处的状态。
// 只有节点的处理人能处理；同一节点只会处理成功一次
func (obj *WorkOrderInstance) HandleCurrentNode(user *SystemUser, wantStatus string, pass bool, output string) error {
	if obj.Status != wantStatus || obj.CurrentFlowNode == "" {
		return ErrWorkOrderChanged
	}
	if !slices.Contains(WorkOrderHandlerNames(user), obj.CurrentFlowNode) {
		return ErrWorkOrderNotHandler
	}
	var nodes []WorkOrderFlowNode
	if err := json.Unmarshal([]byte(obj.ActualFlowData), &nodes); err != nil {
		return errors.New("工单流程数据解析失败")
	}
	index := slices.IndexFunc(nodes, func(n WorkOrderFlowNode) bool {
		return n.ActualUser == "" && n.DefineUserOrGroup == obj.CurrentFlowNode
	})
	if index < 0 {
		return ErrWorkOrderChanged
	}
	nodes[index].ActualUser = user.Username
	nodes[index].EndTime = time.Now().Format("2006-01-02 15:04:05")
	nodes[index].IsPassOrIsSuccess = pass
	nodes[index].OutPut = output

	status, handler := common.WORKORDER_INSTANCE_APPROVAL_REJECT, ""
	if pass {
		status, handler = NextFlowStep(nodes, index+1)
	}
	flowData, err := json.Marshal(nodes)
	if err != nil {
		return err
	}
	// 带上旧状态作条件，避免两个人同时处理时互相覆盖。用 map 更新，才能把当前节点清空
	res := Db.Model(&WorkOrderInstance{}).
		Where("id = ? AND status = ? AND current_flow_node = ? AND actual_flow_data = ?", obj.ID, obj.Status, obj.CurrentFlowNode, obj.ActualFlowData).
		Updates(map[string]interface{}{"status": status, "current_flow_node": handler, "actual_flow_data": string(flowData)})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrWorkOrderChanged
	}
	obj.Status, obj.CurrentFlowNode, obj.ActualFlowData = status, handler, string(flowData)
	return nil
}

// HasHandledNode 是否已有人审批或执行过
func (obj *WorkOrderInstance) HasHandledNode() bool {
	var nodes []WorkOrderFlowNode
	if err := json.Unmarshal([]byte(obj.ActualFlowData), &nodes); err != nil {
		return true
	}
	return slices.ContainsFunc(nodes, func(n WorkOrderFlowNode) bool { return n.ActualUser != "" && !n.isStart() })
}
