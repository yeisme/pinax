package api

import (
	"net/http"
	"net/url"

	"github.com/yeisme/pinax/internal/app"
	catalogschema "github.com/yeisme/pinax/internal/transportcatalog/schema"
)

func (s *Server) handleReaderMeta(w http.ResponseWriter, r *http.Request, objectID string) {
	const command = "reader.meta"
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		writeReaderError(w, r, command, app.ReaderError("reader_request_invalid", "Document metadata accepts GET only", ""), http.StatusMethodNotAllowed)
		return
	}
	for _, scope := range []string{app.ReaderScopeMetadata, app.ReaderScopeBody, app.ReaderScopeRelations} {
		if s.requireReaderScope(w, r, scope) == nil {
			return
		}
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || (len(q) > 0 && (len(q) != 1 || len(q["revision"]) != 1 || q.Get("revision") == "" || len(q.Get("revision")) > catalogschema.ReaderRevisionMaxLength)) {
		writeReaderError(w, r, command, app.ReaderError("reader_request_invalid", "Document metadata accepts one optional revision", ""), http.StatusBadRequest)
		return
	}
	p, err := s.service.ReaderMeta(r.Context(), s.vault, s.readerSessionInfo(r), objectID, q.Get("revision"))
	writeReaderProjection(w, command, p, err, http.StatusBadRequest)
}
