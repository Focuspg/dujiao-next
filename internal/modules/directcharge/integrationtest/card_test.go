package directcharge_test

import (
	"context"
	"errors"
	"testing"
	"time"

	directchargeapp "github.com/dujiao-next/internal/modules/directcharge/application"
	directchargecontract "github.com/dujiao-next/internal/modules/directcharge/contract"
	directchargedomain "github.com/dujiao-next/internal/modules/directcharge/domain"
	"github.com/dujiao-next/internal/shared/jsonslice"
)

func (f *fakeUpstream) CardStatus(_ context.Context, cardID int64) (string, error) {
	return f.cardStatus[cardID], nil
}

func (e *env) setBackupCards(t *testing.T, ids ...uint) {
	t.Helper()
	if err := e.db.Model(&directchargedomain.Spec{}).Where("id = ?", e.spec.ID).
		Update("backup_card_ids", jsonslice.Uints(ids)).Error; err != nil {
		t.Fatalf("set backup cards: %v", err)
	}
}

// rejectCards 对指定卡返回卡相关拒绝，其它卡正常受理
func rejectCards(code string, cards ...int64) func(req directchargecontract.UpstreamOrderRequest) (*directchargecontract.UpstreamOrder, error) {
	rejected := map[int64]bool{}
	for _, id := range cards {
		rejected[id] = true
	}
	return func(req directchargecontract.UpstreamOrderRequest) (*directchargecontract.UpstreamOrder, error) {
		if rejected[req.CardID] {
			return nil, &directchargecontract.UpstreamError{Kind: directchargecontract.UpstreamKindCard, Code: code}
		}
		return acceptedOrder(int64(600)+req.CardID, "queued")(req)
	}
}

func TestWorkerSwitchesToBackupCardWhenCardRejected(t *testing.T) {
	e := setup(t)
	e.setBackupCards(t, 2, 3)
	e.upstream.createFn = rejectCards("CARD_CAPACITY_REACHED", 1)
	e.paidTask(t)

	task := e.cycle(t, 0)
	if task.Status != directchargedomain.TaskReady || task.ErrorKind != "" || e.alerts.has("direct_charge_review") {
		t.Fatalf("card rejection must not go to review: %+v", task)
	}
	task = e.cycle(t, time.Second)
	if task.Status != directchargedomain.TaskProcessing || task.AttemptCount != 2 {
		t.Fatalf("task should be resubmitted with the backup card: %+v", task)
	}
	if got := e.upstream.created[1].CardID; got != 2 {
		t.Fatalf("expected backup card 2, got %d", got)
	}
	if e.upstream.created[1].ClientRequestID == e.upstream.created[0].ClientRequestID {
		t.Fatalf("switching card must use a new request id")
	}
}

func TestWorkerSkipsFrozenCardBeforeSubmit(t *testing.T) {
	e := setup(t)
	e.setBackupCards(t, 2)
	e.upstream.cardStatus = map[int64]string{1: "FROZEN", 2: "ACTIVE"}
	e.upstream.createFn = acceptedOrder(700, "queued")
	e.paidTask(t)

	task := e.cycle(t, 0)
	if task.Status != directchargedomain.TaskProcessing || len(e.upstream.created) != 1 || e.upstream.created[0].CardID != 2 {
		t.Fatalf("frozen primary card must be skipped: %+v created=%+v", task, e.upstream.created)
	}
}

func TestWorkerWaitsAndAlertsOnceWhenNoCardUsable(t *testing.T) {
	e := setup(t)
	e.setBackupCards(t, 2)
	e.upstream.createFn = rejectCards("CARD_COOLING_DOWN", 1, 2)
	e.paidTask(t)

	e.cycle(t, 0)
	task := e.cycle(t, time.Second)
	if task.Status != directchargedomain.TaskReady || len(e.upstream.created) != 2 {
		t.Fatalf("both cards should be tried once: %+v created=%d", task, len(e.upstream.created))
	}
	task = e.cycle(t, time.Second)
	if task.ErrorKind != directchargecontract.UpstreamKindCard || len(e.upstream.created) != 2 || !e.alerts.has("direct_charge_upstream_blocked") {
		t.Fatalf("no usable card should wait with an alert: %+v created=%d", task, len(e.upstream.created))
	}
	alerts := len(e.alerts.alerts)
	task = e.cycle(t, 6*time.Minute)
	if len(e.alerts.alerts) != alerts || len(e.upstream.created) != 2 || task.Status == directchargedomain.TaskReview {
		t.Fatalf("waiting must not re-alert or resubmit: %+v alerts=%d", task, len(e.alerts.alerts))
	}

	// 冷却类拒绝只搁置 10 分钟，过后重新尝试首选卡
	e.upstream.createFn = acceptedOrder(800, "queued")
	task = e.cycle(t, 5*time.Minute)
	if task.Status != directchargedomain.TaskProcessing || e.upstream.created[len(e.upstream.created)-1].CardID != 1 {
		t.Fatalf("primary card should be retried after the bench expires: %+v", task)
	}
}

func TestSpecBackupCardsAreNormalized(t *testing.T) {
	e := setup(t)
	input := directchargeapp.SpecInput{
		ProductID: 8, SKUID: 80, UpstreamProduct: "gpt", UpstreamPlan: "plus", PaymentCountry: "PH", PaymentCurrency: "PHP",
		CardID: 2, BackupCardIDs: []int64{5, 2, 5, 7}, Enabled: true,
	}
	spec, err := e.service.SaveSpec(0, input)
	if err != nil {
		t.Fatalf("save spec: %v", err)
	}
	if got := spec.CardCandidates(); len(got) != 3 || got[0] != 2 || got[1] != 5 || got[2] != 7 {
		t.Fatalf("unexpected card candidates %v", got)
	}
	input.SKUID, input.BackupCardIDs = 81, []int64{0}
	if _, err := e.service.SaveSpec(0, input); !errors.Is(err, directchargecontract.ErrInvalidSpec) {
		t.Fatalf("non-positive backup card id must be rejected, got %v", err)
	}
	// 只改备用卡不提升版本
	input.SKUID, input.BackupCardIDs = 80, []int64{9}
	if spec, err = e.service.SaveSpec(spec.ID, input); err != nil || spec.Version != 1 {
		t.Fatalf("changing backup cards must not bump version: %+v %v", spec, err)
	}
}
