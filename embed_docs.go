package pinax

import (
	"embed"
	"sync"

	"github.com/yeisme/agentkit/embeddeddocs"
)

// EmbeddedDocs embeds the canonical offline Pinax documentation topics.
//
//go:embed embedded/docs/*.md
var EmbeddedDocs embed.FS

var (
	docsStoreOnce sync.Once
	docsStoreInst *embeddeddocs.Store
)

// DocsStore returns the process-wide embedded documentation store for Pinax,
// layered with optional local overrides in ~/.pinax/docs.
func DocsStore() *embeddeddocs.Store {
	docsStoreOnce.Do(func() {
		store, err := embeddeddocs.NewStore(
			EmbeddedDocs,
			embeddeddocs.WithAppName("pinax"),
			embeddeddocs.WithCLIName("pinax"),
			embeddeddocs.WithDefaultOverrideDir(),
		)
		if err != nil {
			// Embedded baseline is compile-time verified by unit tests; fall back
			// without override dir if home resolution fails.
			store, _ = embeddeddocs.NewStore(
				EmbeddedDocs,
				embeddeddocs.WithAppName("pinax"),
				embeddeddocs.WithCLIName("pinax"),
			)
		}
		docsStoreInst = store
	})
	return docsStoreInst
}
