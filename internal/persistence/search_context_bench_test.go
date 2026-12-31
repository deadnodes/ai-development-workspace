package persistence_test

import (
	"context"
	"fmt"
	"math/rand"
	"net/url"
	"os"
	"path/filepath"
	"releasecontrol/internal/application"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/persistence"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

type contextBenchStore interface {
	application.Store
	Close()
}

func benchmarkContextState() domain.State {
	vocab := make([]string, 0, 300)
	for _, prefix := range strings.Fields("авто инфра дата сеть служба модуль поиск запись контур релиз версия задача доступ ресурс журнал") {
		for _, root := range strings.Fields("система процесс проверка таблица связь событие метрика поток пакет маршрут") {
			vocab = append(vocab, prefix+root)
		}
	}
	for _, prefix := range strings.Fields("build release source search data code task event state graph cloud local remote secure fast shared") {
		for _, root := range strings.Fields("pipeline context service record index module worker report cache signal") {
			vocab = append(vocab, prefix+root)
		}
	}
	rng := rand.New(rand.NewSource(42))
	st := domain.EmptyState()
	st.Products = []domain.Product{{Meta: domain.Meta{ID: "p"}, Name: "Benchmark product"}}
	for i := 0; i < 300; i++ {
		st.Features = append(st.Features, domain.Feature{Meta: domain.Meta{ID: fmt.Sprintf("f%03d", i), ProductID: "p"}, Title: fmt.Sprintf("Feature %d", i), Status: "planned"})
	}
	for i := 0; i < 6000; i++ {
		kind := "progress"
		if i%10 == 0 {
			kind = "decision"
		}
		words := make([]string, 0, 70)
		for j := 0; j < 65; j++ {
			words = append(words, vocab[rng.Intn(len(vocab))])
		}
		if i%100 != 0 {
			words = append(words, "контекст")
		}
		if i%10 == 0 {
			words = append(words, "маркерредкий")
		}
		text := strings.Join(words, " ")
		st.Memories = append(st.Memories, domain.Memory{Meta: domain.Meta{ID: fmt.Sprintf("m%04d", i), ProductID: "p", FeatureID: fmt.Sprintf("f%03d", i%300), CreatedAt: time.Unix(int64(i), 0)}, Kind: kind, Title: fmt.Sprintf("Record %d", i), Body: text})
	}
	return st
}

func BenchmarkSearchContextService(b *testing.B) {
	ctx := context.Background()
	fixture := benchmarkContextState()
	backends := []struct {
		name string
		open func(*testing.B) contextBenchStore
	}{
		{"sqlite", func(b *testing.B) contextBenchStore {
			s, e := persistence.OpenSQLite(ctx, filepath.Join(b.TempDir(), "search.db"))
			if e != nil {
				b.Fatal(e)
			}
			return s
		}},
	}
	if dsn := os.Getenv("TEST_DATABASE_URL"); dsn != "" {
		backends = append(backends, struct {
			name string
			open func(*testing.B) contextBenchStore
		}{"postgres", func(b *testing.B) contextBenchStore {
			conn, e := pgx.Connect(ctx, dsn)
			if e != nil {
				b.Fatal(e)
			}
			schema := fmt.Sprintf("search_bench_%d", time.Now().UnixNano())
			if _, e = conn.Exec(ctx, "CREATE SCHEMA "+pgx.Identifier{schema}.Sanitize()); e != nil {
				b.Fatal(e)
			}
			b.Cleanup(func() { conn.Exec(ctx, "DROP SCHEMA "+pgx.Identifier{schema}.Sanitize()+" CASCADE"); conn.Close(ctx) })
			u, e := url.Parse(dsn)
			if e != nil {
				b.Fatal(e)
			}
			v := u.Query()
			v.Set("search_path", schema)
			u.RawQuery = v.Encode()
			s, e := persistence.Open(ctx, u.String())
			if e != nil {
				b.Fatal(e)
			}
			return s
		}})
	}
	for _, backend := range backends {
		b.Run(backend.name, func(b *testing.B) {
			store := backend.open(b)
			defer store.Close()
			if e := store.Update(ctx, func(st *domain.State) error { *st = fixture; return nil }); e != nil {
				b.Fatal(e)
			}
			service := application.New(store)
			for _, tc := range []struct{ name, query string }{{"rare", "маркерредкий"}, {"three_words", "маркерредкий контекст buildpipeline"}, {"frequent", "контекст"}} {
				b.Run(tc.name, func(b *testing.B) {
					b.ResetTimer()
					for i := 0; i < b.N; i++ {
						if _, e := service.SearchContext(ctx, domain.ContextSearchRequest{ProductID: "p", Query: tc.query, Limit: 10}); e != nil {
							b.Fatal(e)
						}
					}
				})
			}
		})
	}
}
