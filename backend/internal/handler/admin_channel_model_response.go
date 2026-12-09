package handler

import (
	"yingce/backend/internal/model"
	"yingce/backend/internal/service"
)

// 成本字段只在已通过 service 管理员校验的模型编辑接口中显式投影。
type adminChannelModelPriceTier struct {
	model.ChannelModelPriceTier
	CostPricing model.CreditCostPricing `json:"costPricing"`
}

type adminChannelModelResponse struct {
	model.ChannelModel
	PriceTiers []adminChannelModelPriceTier `json:"priceTiers"`
}

func adminChannelModel(item model.ChannelModel) adminChannelModelResponse {
	// 保存响应也要回显工作流绑定（节点图 / 字段绑定 / 产物节点），
	// 否则管理员刚粘完 JSON 时看不到已保存内容，只能刷新列表。
	items := []model.ChannelModel{item}
	service.AttachChannelModelWorkflowBindings(items)
	tiers := make([]adminChannelModelPriceTier, 0, len(item.PriceTiers))
	for _, tier := range item.PriceTiers {
		tiers = append(tiers, adminChannelModelPriceTier{ChannelModelPriceTier: tier, CostPricing: tier.CostPricing})
	}
	return adminChannelModelResponse{ChannelModel: items[0], PriceTiers: tiers}
}

type adminChannelModelListResponse struct {
	adminChannelModelResponse
	ChannelName    string `json:"channelName"`
	ChannelEnabled bool   `json:"channelEnabled"`
}
