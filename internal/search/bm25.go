package search

import (
	"math"
	"sort"
	"strings"
	"sync"
	"unicode"
)

// Document is a searchable memory record.
type Document struct {
	ID   string
	Text string
}

// Result is one deterministic BM25 result.
type Result struct {
	ID    string
	Score float64
}

// Index is an in-memory code-aware BM25 index.
// PostgreSQL remains the durable source of truth in the full service.
type Index struct {
	mu      sync.RWMutex
	k1      float64
	b       float64
	docs    map[string]Document
	lengths map[string]int
	terms   map[string]map[string]int
	df      map[string]int
	total   int
}

// NewIndex creates a BM25 index with standard BM25 parameters.
func NewIndex(k1, b float64) *Index {
	if k1 <= 0 {
		k1 = 1.2
	}
	if b < 0 || b > 1 {
		b = 0.75
	}
	return &Index{
		k1:      k1,
		b:       b,
		docs:    make(map[string]Document),
		lengths: make(map[string]int),
		terms:   make(map[string]map[string]int),
		df:      make(map[string]int),
	}
}

// Add inserts or replaces a document.
func (idx *Index) Add(doc Document) {
	idx.mu.Lock()
	defer idx.mu.Unlock()

	if old, ok := idx.docs[doc.ID]; ok {
		idx.removeLocked(old.ID)
	}

	tokens := Tokenize(doc.Text)
	counts := make(map[string]int, len(tokens))
	for _, token := range tokens {
		counts[token]++
	}
	for token := range counts {
		if idx.terms[token] == nil {
			idx.terms[token] = make(map[string]int)
		}
		idx.terms[token][doc.ID] = counts[token]
		idx.df[token]++
	}
	idx.docs[doc.ID] = doc
	idx.lengths[doc.ID] = len(tokens)
	idx.total++
}

// Query returns up to limit results ordered by descending score, then ID.
func (idx *Index) Query(query string, limit int) []Result {
	idx.mu.RLock()
	defer idx.mu.RUnlock()

	if limit <= 0 || idx.total == 0 {
		return nil
	}
	queryTerms := unique(Tokenize(query))
	if len(queryTerms) == 0 {
		return nil
	}

	avgLength := 0.0
	for _, length := range idx.lengths {
		avgLength += float64(length)
	}
	avgLength /= float64(idx.total)
	if avgLength == 0 {
		return nil
	}

	scores := make(map[string]float64)
	for _, term := range queryTerms {
		postings := idx.terms[term]
		if len(postings) == 0 {
			continue
		}
		idf := math.Log1p((float64(idx.total) - float64(idx.df[term]) + 0.5) / (float64(idx.df[term]) + 0.5))
		for docID, termFrequency := range postings {
			docLength := float64(idx.lengths[docID])
			numerator := float64(termFrequency) * (idx.k1 + 1)
			denominator := float64(termFrequency) + idx.k1*(1-idx.b+idx.b*docLength/avgLength)
			scores[docID] += idf * numerator / denominator
		}
	}

	results := make([]Result, 0, len(scores))
	for id, score := range scores {
		results = append(results, Result{ID: id, Score: score})
	}
	sort.Slice(results, func(i, j int) bool {
		if results[i].Score == results[j].Score {
			return results[i].ID < results[j].ID
		}
		return results[i].Score > results[j].Score
	})
	if limit < len(results) {
		results = results[:limit]
	}
	return results
}

// Tokenize splits code-aware identifiers and keeps exact searchable forms.
func Tokenize(input string) []string {
	var tokens []string
	for _, raw := range lexicalRuns(input) {
		parts := splitIdentifier(raw)
		if len(parts) == 0 {
			continue
		}
		if len(parts) > 1 {
			tokens = append(tokens, strings.ToLower(raw))
		}
		tokens = append(tokens, parts...)
	}
	return tokens
}

func lexicalRuns(input string) []string {
	var runs []string
	var current []rune
	flush := func() {
		if len(current) > 0 {
			runs = append(runs, string(current))
			current = current[:0]
		}
	}
	for _, r := range input {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' {
			current = append(current, r)
		} else {
			flush()
		}
	}
	flush()
	return runs
}

func splitIdentifier(raw string) []string {
	var parts []string
	var current []rune
	flush := func() {
		if len(current) > 0 {
			parts = append(parts, strings.ToLower(string(current)))
			current = current[:0]
		}
	}
	for _, r := range raw {
		if r == '_' {
			flush()
			continue
		}
		if len(current) > 0 && unicode.IsUpper(r) && unicode.IsLower(current[len(current)-1]) {
			flush()
		}
		current = append(current, r)
	}
	flush()
	return parts
}

func unique(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	result := make([]string, 0, len(values))
	for _, value := range values {
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	return result
}

func (idx *Index) removeLocked(id string) {
	for term, postings := range idx.terms {
		if _, ok := postings[id]; !ok {
			continue
		}
		delete(postings, id)
		idx.df[term]--
		if len(postings) == 0 {
			delete(idx.terms, term)
			delete(idx.df, term)
		}
	}
	delete(idx.docs, id)
	delete(idx.lengths, id)
	idx.total--
}
