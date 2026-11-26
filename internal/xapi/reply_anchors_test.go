package xapi

import (
	"encoding/json"
	"fmt"
	"testing"
)

func TestProfileReplyContinuityAnchors(t *testing.T) {
	item := func(id string) string {
		return fmt.Sprintf(`{"tweet_results":{"result":{"rest_id":%q,"core":{"user_results":{"result":{"rest_id":"42","legacy":{"screen_name":"target","name":"Target"}}}},"legacy":{"full_text":"reply","conversation_id_str":"root","in_reply_to_status_id_str":"root"}}}}`, id)
	}
	module := `{"content":{"items":[` +
		`{"dispensable":true,"item":{"itemContent":` + item("100") + `}},` +
		`{"dispensable":false,"item":{"itemContent":` + item("200") + `}},` +
		`{"item":{"itemContent":` + item("90") + `}}]}}`
	standalone := `{"content":{"itemContent":` + item("180") + `}}`
	pinned := `{"type":"TimelinePinEntry","entry":{"content":{"itemContent":` + item("80") + `}}}`
	raw := json.RawMessage(`[{"type":"TimelineAddEntries","entries":[` + module + `,` + standalone + `]},` + pinned + `]`)
	p, err := parseStrictTimelineInstructionsWith(raw, strictParseOptions{profileReplyAnchors: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.tweets) != 5 {
		t.Fatalf("lost contextual replies: %+v", p.tweets)
	}
	for _, post := range p.tweets {
		want := post.ID == "200" || post.ID == "180"
		if post.continuityAnchor != want {
			t.Errorf("id=%s anchor=%t want=%t", post.ID, post.continuityAnchor, want)
		}
	}
	// An old contextual reply may later appear at its own chronological slot.
	// Deduplication retains the post and upgrades its provenance in that case.
	raw = json.RawMessage(`[{"entries":[` + module + `,{"content":{"itemContent":` + item("100") + `}}]}]`)
	p, err = parseStrictTimelineInstructionsWith(raw, strictParseOptions{profileReplyAnchors: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.tweets) != 3 || !p.tweets[0].continuityAnchor {
		t.Fatalf("duplicate focal item lost: %+v", p.tweets)
	}
}
