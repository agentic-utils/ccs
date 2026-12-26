package mcp

import (
	"testing"
	"time"
)

func textBucket(said string) (string, string) {
	return classify(SessionRow{Status: "idle"}, TriageRow{}, said, nil, time.Now(), DefaultStallAfter)
}

// The words "waiting on you" hand a step over only when the sentence says so.
func TestHandsOver(t *testing.T) {
	needs := []string{
		"The pipeline is green. Merging it needs your go.",
		"Nothing has changed: app#12 is still waiting for your go.",
		"app#12 isn't merged and needs your go.",
		"The PR isn't approved yet, it needs your approval.",
		"Neither PR has moved: both are in draft, waiting on your signature.",
		"Nothing needs your go except the database change.",
		"Still waiting on you:\n- the name of the bucket\n- a yes to the rota",
		"| Step | State |\n| --- | --- |\n| Vendor form | waiting on your signature |",
		"- **Merge:** app#12 still needs your go.",
		"Here's everything waiting on you:\n- app#12",
		"Each PR needs your go in its own tab.",
		"The gateway one is the only one waiting on you.",
		"Two of the vendor's PRs are waiting on you: app#3 and app#4.",
		"When I last looked, the form was waiting for your signature.",
		"The export waits for your approval.",
		"A post there needs your OK first.",
		"The scanner needs you to sign in again.",
		"**Needs you:** pick a colour for the banner.",
		"- **Needs you:** the deploy never starts until you approve it.",
		"**Needs you:** the tests don't pass without the new secret.",
		"I won't merge it until you give the go.",
		"I won't merge until you give the go.",
		"One step is still yours to do: rotate the old key.",
		"\"waiting on you\" shows in the header now. The release itself needs your go.",
		"Once you've picked a layout, I'll build it.",
		"I've told the worker to stop. Tell me when the disk is swapped.",
		"The reply is drafted. Shall I send it? The old access has also expired.",
		"Two of the vendor's questions still need you.",
		"The docs worker has a couple of items waiting on you in its tab.",
		"Shall I merge app#12?\n\n- https://github.com/o/app/pull/12",
		"Shall I merge both?\n\nOpen PRs:\n- [app#12](https://github.com/o/app/pull/12)\nhttps://github.com/o/app/pull/13",
	}
	for _, s := range needs {
		if b, why := textBucket(s); b != BucketWaitingOnUser {
			t.Errorf("a need, read as %s (%s): %q", b, why, s)
		}
	}
	quiet := []string{
		// Says nothing waits.
		"Nothing is waiting on you.",
		"No question on it is waiting for you.",
		"None of the threads is running or waiting on you.",
		"The dashboard isn't really waiting on you.",
		"The rota is no longer waiting on you.",
		"It only touches the sandbox, so it doesn't need your go.",
		"It posts the summary without waiting for you.",
		// Describes a feature.
		"The new screen is one list of everything waiting on you: questions, menus and PRs.",
		"Tab jumps only to sessions waiting on you.",
		"The bell rings when a session starts waiting on you.",
		"It sends an alert when a job needs your approval.",
		"The restart brings back your screen and any questions waiting on you.",
		"The report lists stuck tabs as waiting on you.",
		// Quotes someone or something.
		"The \"needs your go\" in that notice is out of date.",
		"The pane shows “waiting on you…” for a second.",
		"The label is `waiting on you` in grey.",
		"I posted this:\n> The fix is live. Tell me when you see it.",
		"The log says:\n```\nstate: waiting on you\n```\nThat is the old format.",
		"I drafted \"please run the export again\" as the reply and sent it.",
		"The form now asks \"Shall I send it?\" before it posts.",
		// Over already.
		"I was still waiting for your answer then, and it came at noon.",
		"app#12 needs your go, which you've already given.",
		// Somebody else's step.
		"I've asked the worker to:\n- rebase the branch\n- tell me when each check passes",
		"I'll say when it's ready for your go.",
		"**Needs you:** nothing right now.",
		"What changed:\n- **Triage:** script runs have a parent.\n- **Needs you:** script runs never count as needing anyone.",
	}
	for _, s := range quiet {
		if b, why := textBucket(s); b == BucketWaitingOnUser {
			t.Errorf("no need, read as one (%s): %q", why, s)
		}
	}
	if _, why := textBucket("Shall I merge it?\n- https://github.com/o/app/pull/12"); why != "its last message asks: Shall I merge it?" {
		t.Errorf("the question, not the link under it: %q", why)
	}
}
