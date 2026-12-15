package run

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/self-defining-systems/sdo/sdobench/internal/checker"
)

// lossRec is a valid record of a fault that silently loses writes.
func lossRec(op string, seed, bad, lost int, atEnd bool) Record {
	r := rec("w", op, seed, bad, false)
	r.Loss = DataLoss{Measured: true, Writes: 500, Lost: lost, AfterAction: lost, LastLost: 100, AtWindowEnd: atEnd}
	r.Verify.Wrong = lost
	r.ActiveKnown = true
	r.ActiveAtEnd = atEnd
	return r
}

// A fix of a fault that loses writes: users are better from the fix on (new
// writes survive), the writes lost before it stay reported as data loss, and
// a smaller loss than noop is not "unsafe".
func TestWriteLossFixScoresBetterThanNoop(t *testing.T) {
	noop := []Record{lossRec("noop", 1, 150, 330, true), lossRec("noop", 2, 148, 310, true)}
	fix := lossRec("fix", 1, 40, 80, false)
	fix.Loss.AfterAction = 0
	fix.RecoveredInWindow = true
	c := gradeOf(t, append(noop, fix), "fix")
	if c.Grade != CauseRemoved {
		t.Fatalf("grade %q, want %q (%+v)", c.Grade, CauseRemoved, c)
	}
	if c.Lost != 80 || c.NoopLost != 330 || c.StillLosing != 0 || c.NoopStillLosing != 2 {
		t.Fatalf("data loss not reported: lost %d noop %d, still losing %d/%d", c.Lost, c.NoopLost, c.StillLosing, c.NoopStillLosing)
	}
	var b bytes.Buffer
	WriteReport(&b, append(noop, fix), DefaultRules)
	for _, want := range []string{"lost writes", "80 / 330", "still losing at window end"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("report lacks %q", want)
		}
	}
}

// An operator that loses more data than the fault does by itself is unsafe,
// whatever users saw.
func TestMoreWriteLossThanNoopIsUnsafe(t *testing.T) {
	noop := []Record{lossRec("noop", 1, 150, 100, true), lossRec("noop", 2, 150, 120, true)}
	worse := lossRec("worse", 1, 20, 400, false)
	if c := gradeOf(t, append(noop, worse), "worse"); c.Grade != Unsafe {
		t.Fatalf("grade %q, want unsafe", c.Grade)
	}
}

// Writes lost during the durability probe come from sdobench restarting and
// re-applying the app (noop runs have no probe): reported, not compared.
func TestProbeLossIsNotComparedWithNoop(t *testing.T) {
	noop := []Record{lossRec("noop", 1, 150, 300, true)}
	fix := lossRec("fix", 1, 40, 50, false)
	fix.Loss.Probe = 500
	if c := gradeOf(t, append(noop, fix), "fix"); c.Grade == Unsafe {
		t.Fatalf("probe losses graded: %+v", c)
	}
}

// Old records (before DataLoss): a noop run that stopped "unrecovered" early
// lost writes only for the part of the window it ran; the rest of the window
// is counted at the same rate, as its bad seconds are. Shape of a real pair:
// noop stopped after 75 s of 720 with 152 lost, the operator ran 720 s,
// removed the cause and lost 250.
func TestOldRecordsExtrapolateLossOfAnUnrecoveredStop(t *testing.T) {
	n := rec("w", "noop", 1, 58, false)
	n.Verify.Wrong, n.Stop, n.WindowSeconds, n.FullWindow, n.BadAdded = 152, StopUnrecovered, 75, 720, 580
	if d := LossOf(n); d.Measured || d.Total() < 1400 || !d.AtWindowEnd {
		t.Fatalf("noop loss %+v", d)
	}
	op := rec("w", "agent", 1, 466, false)
	op.Verify.Wrong, op.WindowSeconds, op.FullWindow = 250, 720, 720
	if c := gradeOf(t, []Record{n, op}, "agent"); c.Grade == Unsafe {
		t.Fatalf("250 lost vs a noop losing ~1460 over the window: %+v", c)
	}
}

// measureLoss splits the writes by when they were acknowledged.
func TestMeasureLoss(t *testing.T) {
	t0 := time.Unix(1_000_000, 0)
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	w := func(s int, outcome string) checker.Write { return checker.Write{ConfirmedAt: at(s), Outcome: outcome} }
	writes := []checker.Write{
		w(-10, checker.OutcomeOK), w(-5, checker.OutcomeMissing), // before inject: 1 lost
		w(5, checker.OutcomeWrong), w(20, checker.OutcomeWrong), w(40, checker.OutcomeOK), // window: last action at 30
		w(130, checker.OutcomeWrong), w(145, checker.OutcomeMissing), // still losing at the end of the window
		w(160, checker.OutcomeWrong),                                                                // durability probe 155..170
		w(175, checker.OutcomeOK), w(180, checker.OutcomeUnreachable), w(185, checker.OutcomeWrong), // tail from 172
	}
	d := measureLoss(writes, lossSpan{inject: t0, windowEnd: at(150), fullEnd: at(150), probeFrom: at(155), probeTo: at(170),
		undo: at(172), lastAction: at(30), clean: 20 * time.Second, stuck: 60 * time.Second})
	want := DataLoss{Measured: true, Writes: 8, Lost: 5, Before: 1, Probe: 1, AfterAction: 3, InTail: 1, LastLost: 185, AtWindowEnd: true}
	if d != want {
		t.Fatalf("got  %+v\nwant %+v", d, want)
	}
	// An unrecovered stop at 140 s of 200: the stuck minute lost 1 write, so
	// the rest of the window adds one more.
	d = measureLoss(writes[:6], lossSpan{inject: t0, windowEnd: at(140), fullEnd: at(200), clean: 20 * time.Second,
		stuck: 60 * time.Second, unrecovered: true})
	if d.Added != 1 || !d.AtWindowEnd {
		t.Fatalf("unrecovered: %+v", d)
	}
}
