//go:build bleve

package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/blevesearch/bleve/v2"
	"github.com/blevesearch/bleve/v2/search/query"
)

type bleveStore struct {
	idx bleve.Index
	and bool
}

func (s *bleveStore) SetAnd(and bool) { s.and = and }

func init() {
	engineName = "github.com/blevesearch/bleve/v2"
	newStore = func() Store { return &bleveStore{} }
}

func (s *bleveStore) Open(dir string) error {
	p := filepath.Join(dir, "cards.bleve")
	var err error
	if _, statErr := os.Stat(p); statErr == nil {
		s.idx, err = bleve.Open(p)
	} else {
		s.idx, err = bleve.New(p, bleve.NewIndexMapping())
	}
	return err
}

func (s *bleveStore) InsertBatch(cards []Card) error {
	b := s.idx.NewBatch()
	for _, c := range cards {
		doc := map[string]interface{}{
			"fingerprint": c.Fingerprint,
			"signature":   c.Signature,
			"symbols":     c.Symbols,
			"files":       c.Files,
			"text":        c.Text,
		}
		if err := b.Index(strconv.Itoa(c.ID), doc); err != nil {
			return err
		}
	}
	return s.idx.Batch(b)
}

func (s *bleveStore) Search(tokens []string, limit int) (int, error) {
	q := bleve.NewMatchQuery(strings.Join(tokens, " "))
	if s.and {
		q.SetOperator(query.MatchQueryOperatorAnd)
	}
	res, err := s.idx.Search(bleve.NewSearchRequestOptions(q, limit, 0, false))
	if err != nil {
		return 0, err
	}
	return len(res.Hits), nil
}

func (s *bleveStore) Exact(fp string) (int, error) {
	q := bleve.NewTermQuery(fp)
	q.SetField("fingerprint")
	res, err := s.idx.Search(bleve.NewSearchRequestOptions(q, 1, 0, false))
	if err != nil {
		return 0, err
	}
	return len(res.Hits), nil
}

func (s *bleveStore) Close() error { return s.idx.Close() }
