package application

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/dujiao-next/internal/logger"
	directchargecontract "github.com/dujiao-next/internal/modules/directcharge/contract"
	directchargedomain "github.com/dujiao-next/internal/modules/directcharge/domain"
)

const (
	// cardBenchShort 卡暂时忙（冷却、占用、注资中、状态非 ACTIVE）时的搁置时长
	cardBenchShort = 10 * time.Minute
	// cardBenchLong 卡次数用完、过期、套餐不支持等较持久的问题的搁置时长
	cardBenchLong = 6 * time.Hour
	// cardStatusTimeout 下单前查询单张卡状态的超时
	cardStatusTimeout = 10 * time.Second

	cardStatusActive = "ACTIVE"
)

// 暂时性的卡拒绝码：过一会儿通常就能恢复
var shortCardCodes = map[string]bool{
	"CARD_IN_USE":              true,
	"CARD_COOLING_DOWN":        true,
	"CARD_FUNDING_BUSY":        true,
	"CARD_DETAILS_UNAVAILABLE": true,
	"CARD_STATUS_NOT_ACTIVE":   true,
}

// cardBench 记录被上游拒绝或状态不可用的卡，搁置期内选卡时跳过。
// 只保存在进程内存中：重启后清空，最坏情况是再被上游拒绝一次后重新搁置。
type cardBench struct {
	mu    sync.Mutex
	until map[int64]time.Time
}

func (b *cardBench) put(cardID int64, until time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.until == nil {
		b.until = map[int64]time.Time{}
	}
	b.until[cardID] = until
}

func (b *cardBench) benched(cardID int64, now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	until, ok := b.until[cardID]
	if !ok {
		return false
	}
	if !now.Before(until) {
		delete(b.until, cardID)
		return false
	}
	return true
}

func cardBenchDuration(code string) time.Duration {
	if shortCardCodes[strings.ToUpper(strings.TrimSpace(code))] {
		return cardBenchShort
	}
	return cardBenchLong
}

// benchCard 搁置一张卡
func (s *Service) benchCard(cardID int64, code string) {
	if cardID <= 0 {
		return
	}
	duration := cardBenchDuration(code)
	s.cards.put(cardID, s.now().Add(duration))
	logger.Warnw("directcharge_card_benched", "card_id", cardID, "error_code", code, "duration", duration.String())
}

// pickCard 按规格的卡优先级选出一张当前可用的卡；全部不可用返回 0。
// 能查询卡状态时跳过非 ACTIVE 的卡；查询失败不阻止使用该卡，以上游下单结果为准。
func (s *Service) pickCard(ctx context.Context, spec *directchargedomain.Spec) int64 {
	inspector, _ := s.upstream.(directchargecontract.CardInspector)
	for _, cardID := range spec.CardCandidates() {
		if s.cards.benched(cardID, s.now()) {
			continue
		}
		if inspector != nil {
			callCtx, cancel := context.WithTimeout(ctx, cardStatusTimeout)
			status, err := inspector.CardStatus(callCtx, cardID)
			cancel()
			if err == nil && status != "" && status != cardStatusActive {
				logger.Warnw("directcharge_card_not_active", "card_id", cardID, "status", status)
				s.benchCard(cardID, "CARD_STATUS_NOT_ACTIVE")
				continue
			}
		}
		return cardID
	}
	return 0
}

// waitForCard 规格下所有卡暂时都不可用：任务排队稍后重试，首次进入该状态时提醒站长
func (s *Service) waitForCard(task *directchargedomain.Task) {
	alreadyWaiting := task.ErrorKind == directchargecontract.UpstreamKindCard
	change := s.change(task, task.Status, "no usable card, waiting")
	change.Fields["error_kind"] = directchargecontract.UpstreamKindCard
	change.Fields["next_check_at"] = s.now().Add(retryLong)
	if s.apply(task, change) && !alreadyWaiting {
		s.alertTask(task, alertUpstreamBlocked, directchargecontract.AlertCritical,
			"代充规格的首选卡和备用卡当前都不可用（冻结、次数用完或冷却中），任务会自动重试：请在后台「充值规格」里补充可用的备用卡 ID")
	}
}
