package app

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/beastgotfried/witherdb/internal/codeindex"
	"github.com/beastgotfried/witherdb/internal/gate"
	"github.com/beastgotfried/witherdb/internal/postgres"
	"github.com/beastgotfried/witherdb/internal/search"
)

type Match struct {
	postgres.Memory
	Score     float64  `json:"score"`
	Terms     []string `json:"matched_terms"`
	Freshness string   `json:"freshness"`
}

type Results struct {
	Matches []Match `json:"matches"`
	Partial bool    `json:"partial"`
	Scope   string  `json:"scope"`
}

func (s *Service) query(ctx context.Context, p Project, q Request) (Results, error) {
	result := Results{Matches: []Match{}, Scope: "branch"}
	terms := search.Terms(q.Query)
	if len(terms) > 64 {
		return result, errors.New("query has more than 64 distinct terms")
	}
	if len(terms) == 0 {
		return result, nil
	}
	files, symbols := q.Files, q.Symbols
	if len(files)+len(symbols) > 0 {
		result.Scope = "explicit"
	}
	if q.Line > 0 {
		if len(files) != 1 {
			return result, errors.New("source position requires one file")
		}
		scope, err := codeindex.Resolve(ctx, s.DB, p.ID, p.Root, files[0], q.Line, max(1, q.Column))
		if err != nil {
			return result, err
		}
		files = scope.Files
		symbols = append(symbols, scope.Symbols...)
		result.Scope = "AST"
		if scope.Partial {
			result.Partial = true
			result.Scope = "partial AST"
			if len(scope.Files) == 1 && len(scope.Symbols) == 0 {
				result.Scope = "path fallback"
			}
		}
	}
	var epoch int64
	if err := s.DB.QueryRowContext(ctx, `SELECT head_seq FROM branches WHERE project_id=$1 AND name=$2 AND state IN ('ACTIVE','MERGED')`, p.ID, p.Branch).Scan(&epoch); err != nil {
		return result, err
	}
	key, _ := json.Marshal([]any{p.ID, p.Root, p.Branch, epoch, q.AsOf, terms, files, symbols})
	rank, err := s.queries.load(ctx, gate.Digest(key), func() (ranking, time.Duration, error) {
		return s.rank(ctx, p, q, terms, files, symbols)
	})
	if err != nil {
		return result, err
	}
	result.Partial = result.Partial || rank.Partial
	scores := rank.Scores
	for _, m := range scores {
		if ctx.Err() != nil {
			return result, ctx.Err()
		}
		if m.Score <= 0 {
			continue
		}
		if len(m.Files) > 0 {
			primary := ""
			if m.Kind == "FAILURE_RECEIPT" && strings.HasPrefix(m.Key, receiptPrefix) {
				if err := s.DB.QueryRowContext(ctx, "SELECT primary_target FROM failure_receipts WHERE project_id=$1 AND event_id=$2", p.ID, m.Source).Scan(&primary); err != nil {
					return result, err
				}
			}
			m.Freshness = gate.Freshness(ctx, p.Root, primary, m.Files)
			if m.Freshness == gate.Expired {
				continue
			}
		}
		m.Memory = publicMemory(m.Memory)
		result.Matches = append(result.Matches, m)
		if len(result.Matches) >= q.Limit {
			break
		}
	}
	return result, ctx.Err()
}

type ranking struct {
	Scores  []Match
	Partial bool
}

func (s *Service) rank(ctx context.Context, p Project, q Request, terms, files, symbols []string) (ranking, time.Duration, error) {
	c, err := s.Candidates(ctx, p.ID, p.Branch, q.AsOf, terms, files, symbols, 512)
	if err != nil {
		return ranking{}, 0, err
	}

	corpus := search.Corpus{N: c.N, TotalLength: c.TotalLength, DF: c.DF}
	scores := make([]Match, len(c.Documents))
	workers := 1
	if len(scores) > 64 {
		workers = 4
	}
	var wg sync.WaitGroup
	for start := 0; start < workers; start++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := start; i < len(scores) && ctx.Err() == nil; i += workers {
				m := c.Documents[i]
				score, matched := corpus.Score(terms, m.Text)
				scores[i] = Match{Memory: m, Score: score, Terms: matched, Freshness: "unbound"}
			}
		}()
	}
	wg.Wait()
	sort.Slice(scores, func(i, j int) bool {
		if scores[i].Score == scores[j].Score {
			return scores[i].ID < scores[j].ID
		}
		return scores[i].Score > scores[j].Score
	})

	return ranking{Scores: scores, Partial: c.Partial}, 15 * time.Second, ctx.Err()
}
