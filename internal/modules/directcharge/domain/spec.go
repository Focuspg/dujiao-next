// Package domain 定义账号代充（Session 直充）上下文的实体与状态规则。
package domain

import (
	"strings"
	"time"

	"github.com/dujiao-next/internal/shared/jsonslice"
)

// SupplierZovoCard 当前唯一支持的供应商
const SupplierZovoCard = "zovocard"

// Spec 充值规格：把一个销售 SKU 映射到上游的产品与套餐。
// 实际发往上游的 product/plan/地区/卡全部来自这里，不采信前端字段。
type Spec struct {
	ID              uint              `gorm:"primarykey" json:"id"`
	ProductID       uint              `gorm:"index;not null" json:"product_id"`
	SKUID           uint              `gorm:"column:sku_id;uniqueIndex;not null" json:"sku_id"`
	Supplier        string            `gorm:"type:varchar(32);not null;default:'zovocard'" json:"supplier"`
	UpstreamProduct string            `gorm:"type:varchar(16);not null" json:"upstream_product"`
	UpstreamPlan    string            `gorm:"type:varchar(64);not null" json:"upstream_plan"`
	PaymentCountry  string            `gorm:"type:varchar(8);not null;default:''" json:"payment_country"`
	PaymentCurrency string            `gorm:"type:varchar(8);not null;default:''" json:"payment_currency"`
	CredentialModes jsonslice.Strings `gorm:"type:json" json:"credential_modes"`
	// AllowedCurrentPlans 允许购买的目标账号当前套餐；未配置时只允许 free（首开）
	AllowedCurrentPlans jsonslice.Strings `gorm:"type:json" json:"allowed_current_plans"`
	// CardID 用于支付的上游卡 ID（只用 card_id，不用 raw_card）
	CardID int64 `gorm:"not null;default:0" json:"card_id"`
	// BackupCardIDs 备用卡 ID，按优先级排列；首选卡不可用或被上游拒绝时依次换用
	BackupCardIDs jsonslice.Uints `gorm:"type:json" json:"backup_card_ids"`
	// MaxCostUsdMinor 单笔上游成本上限（订阅实付折美元 + 服务费，美分）；0 表示不限制
	MaxCostUsdMinor int64 `gorm:"not null;default:0" json:"max_cost_usd_minor"`
	// MaxQuoteMinor 上游报价上限（报价币种最小单位）；0 表示不限制
	MaxQuoteMinor int64 `gorm:"not null;default:0" json:"max_quote_minor"`
	// ConcurrencyLimit 同时处于提交/处理中的任务上限
	ConcurrencyLimit int  `gorm:"not null;default:1" json:"concurrency_limit"`
	Enabled          bool `gorm:"not null;default:false;index" json:"enabled"`
	// SubmitPaused 暂停向上游提交（不影响查单）；已付款任务排队等待恢复
	SubmitPaused bool      `gorm:"not null;default:false" json:"submit_paused"`
	Version      int       `gorm:"not null;default:1" json:"version"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

func (Spec) TableName() string { return "directcharge_specs" }

// CardCandidates 按优先级返回可用于下单的卡：首选卡在前，备用卡去重后依次跟上
func (s *Spec) CardCandidates() []int64 {
	if s == nil {
		return nil
	}
	out := make([]int64, 0, 1+len(s.BackupCardIDs))
	seen := map[int64]bool{}
	add := func(id int64) {
		if id > 0 && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	add(s.CardID)
	for _, id := range s.BackupCardIDs {
		add(int64(id))
	}
	return out
}

// AllowsCredentialMode 规格是否接受该凭据模式；未配置时只接受 session
func (s *Spec) AllowsCredentialMode(mode string) bool {
	if s == nil {
		return false
	}
	if len(s.CredentialModes) == 0 {
		return mode == CredentialModeSession
	}
	for _, m := range s.CredentialModes {
		if m == mode {
			return true
		}
	}
	return false
}

// AllowsCurrentPlan 目标账号当前套餐是否允许购买该规格
func (s *Spec) AllowsCurrentPlan(plan string) bool {
	if s == nil {
		return false
	}
	plan = strings.ToLower(strings.TrimSpace(plan))
	if len(s.AllowedCurrentPlans) == 0 {
		return plan == "free"
	}
	for _, p := range s.AllowedCurrentPlans {
		if strings.ToLower(strings.TrimSpace(p)) == plan {
			return true
		}
	}
	return false
}

// 凭据模式（与上游保持一致；本站不收集邮箱密码）
const (
	CredentialModeSession     = "session"
	CredentialModeAccessToken = "access_token"
)
