package headless

import (
	"context"
	"testing"
)

// rereadPub reads src/pub.ts once with an answer that states the topic, then
// commits an unrelated file and reads src/pub.ts again, unchanged, with an
// answer that states nothing.
func rereadPub(t *testing.T, e *runEnv, second func(in *RunInput)) *RunResult {
	t.Helper()
	stated := `{"status":"extracted","from_type":"provider","facts":[{"kind":"produces","to":"orders-v2","transport":"kafka","line":3}]}`
	b := &answerBackend{answers: map[string]string{"src/pub.ts": stated}}
	write(t, e.root, "src/pub.ts", "import { Kafka } from 'kafkajs'\nconst producer = new Kafka({ brokers: [] }).producer()\nproducer.send({ topic: 'orders-v2', messages: [] })\n")
	commitAll(t, e.root, "pub")
	e.newHead(t)
	if _, err := Run(context.Background(), e.input(b, "src/pub.ts")); err != nil {
		t.Fatal(err)
	}
	if found, active, n := topicState(t, e, "orders-v2"); !found || !active || n != 1 {
		t.Fatalf("setup: found=%v active=%v edges=%d", found, active, n)
	}
	write(t, e.root, "src/other.ts", "export const o = 1\n")
	commitAll(t, e.root, "other")
	e.newHead(t)
	b.set("src/pub.ts", producesAnswer(""))
	in := e.input(b, "src/pub.ts")
	if second != nil {
		second(&in)
	}
	res, err := Run(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// A reading that leaves out what the unchanged code still says is not a
// statement that it is gone: the same instructions read the same text, and
// the earlier reading's row is borne out by the file as it is now.
func TestRun_RereadOfUnchangedCodeKeepsWhatTheAnswerOmits(t *testing.T) {
	e := newRunEnv(t)
	res := rereadPub(t, e, nil)
	if _, active, n := topicState(t, e, "orders-v2"); !active || n != 1 {
		t.Errorf("topic active=%v edges=%d after an empty re-read of unchanged code, want active with 1 edge", active, n)
	}
	if res.Retired.Edges != 0 || res.Retired.Nodes != 0 {
		t.Errorf("retired = %+v, want nothing", res.Retired)
	}
	if res.Standing == 0 {
		t.Errorf("standing rows = 0, want the earlier reading's rows counted")
	}
}

// New instructions ask a different question: what the new reading does not
// state is withdrawn, whatever the file still holds.
func TestRun_RereadWithNewInstructionsWithdrawsWhatTheAnswerOmits(t *testing.T) {
	e := newRunEnv(t)
	res := rereadPub(t, e, func(in *RunInput) { in.VersionSuffix = "+next" })
	if _, active, n := topicState(t, e, "orders-v2"); active || n != 0 {
		t.Errorf("topic active=%v edges=%d after a re-read under new instructions, want retired", active, n)
	}
	if res.Standing != 0 {
		t.Errorf("standing rows = %d, want 0 under new instructions", res.Standing)
	}
}

// A change elsewhere in the file leaves the cited line as it was: the earlier
// reading's row still stands although the new answer leaves it out.
func TestRun_RereadOfChangedFileKeepsWhatTheCitedLineStillSays(t *testing.T) {
	e := newRunEnv(t)
	stated := `{"status":"extracted","from_type":"provider","facts":[{"kind":"produces","to":"orders-v2","transport":"kafka","line":3}]}`
	b := &answerBackend{answers: map[string]string{"src/pub.ts": stated}}
	src := "import { Kafka } from 'kafkajs'\nconst producer = new Kafka({ brokers: [] }).producer()\nproducer.send({ topic: 'orders-v2', messages: [] })\n"
	write(t, e.root, "src/pub.ts", src)
	commitAll(t, e.root, "pub")
	e.newHead(t)
	if _, err := Run(context.Background(), e.input(b, "src/pub.ts")); err != nil {
		t.Fatal(err)
	}
	write(t, e.root, "src/pub.ts", src+"export const retries = 3\n")
	commitAll(t, e.root, "retries")
	e.newHead(t)
	b.set("src/pub.ts", producesAnswer(""))
	res, err := Run(context.Background(), e.input(b, "src/pub.ts"))
	if err != nil {
		t.Fatal(err)
	}
	if _, active, n := topicState(t, e, "orders-v2"); !active || n != 1 {
		t.Errorf("topic active=%v edges=%d, want active with 1 edge", active, n)
	}
	if res.Standing == 0 {
		t.Errorf("standing rows = 0")
	}
}
