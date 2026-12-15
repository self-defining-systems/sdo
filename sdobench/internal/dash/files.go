package dash

import (
	"io"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/self-defining-systems/sdo/sdobench/internal/benchview"
)

// maxInline is the largest file shown in the page; bigger ones are downloads.
const maxInline = 2 << 20

// handleFile serves one file of a run directory: never a path outside it,
// never one the operator's view hides, never as a page of this origin
// (nosniff, a sandbox CSP, text as text/plain or JSON, anything else as a
// download).
func (s *Server) handleFile(w http.ResponseWriter, r *http.Request) {
	x, err := s.experiment(r.PathValue("exp"))
	if err != nil {
		apiError(w, 404, err.Error())
		return
	}
	rf, err := runOf(x, r.PathValue("run"))
	if err != nil {
		apiError(w, 404, err.Error())
		return
	}
	dir := s.Root.RunDir(x.Name, rf.ID)
	rel := r.PathValue("path")
	if err := benchview.CheckFile(dir, rel); err != nil {
		apiError(w, 404, "file "+err.Error())
		return
	}
	rel = slash(rel)
	v, _, _ := benchview.Load(filepath.Join(dir, "operator"))
	if hidden(rel, v) {
		apiError(w, 404, "the operator's view hides "+rel)
		return
	}
	p := filepath.Join(dir, filepath.FromSlash(rel))
	f, err := os.Open(p)
	if err != nil {
		apiError(w, 404, err.Error())
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		apiError(w, 500, err.Error())
		return
	}
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "sandbox; default-src 'none'")
	h.Set("Cache-Control", "no-cache")
	download := r.URL.Query().Get("download") != ""
	text := isText(p, st.Size())
	if download || !text {
		h.Set("Content-Type", "application/octet-stream")
		h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": path.Base(rel)}))
		http.ServeContent(w, r, "", st.ModTime(), f)
		return
	}
	if st.Size() > maxInline {
		apiError(w, 413, "too large to show inline: download it")
		return
	}
	if strings.HasSuffix(rel, ".json") {
		h.Set("Content-Type", "application/json; charset=utf-8")
	} else {
		h.Set("Content-Type", "text/plain; charset=utf-8")
	}
	_, _ = io.Copy(w, f)
}
