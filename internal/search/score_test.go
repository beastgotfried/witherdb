package search

import (
	"math"
	"testing"
)

func TestVisibleCorpus(t *testing.T) {
	idx := NewIndex(1.2, 0.75)
	idx.Add(Document{ID: "a", Text: "RefreshToken failed"})
	idx.Add(Document{ID: "b", Text: "token"})
	idx.Add(Document{ID: "c", Text: "other error"})
	c := Corpus{N: 3, TotalLength: 7, DF: map[string]int{"refreshtoken": 1, "refresh": 1, "token": 2}}
	score, matches := c.Score(Terms("RefreshToken token"), "RefreshToken failed")
	if len(matches) != 3 || math.Abs(score-idx.Query("RefreshToken", 2)[0].Score) > 1e-10 {
		t.Fatalf("score %v matches %v", score, matches)
	}
	if score, _ := (Corpus{}).Score(Terms("token"), "token"); score != 0 {
		t.Fatal("empty snapshot matched")
	}
}
