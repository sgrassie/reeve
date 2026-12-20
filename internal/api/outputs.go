package api

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"strconv"

	"github.com/stuart/reeve/internal/outputs"
	"github.com/stuart/reeve/internal/store"
)

// maxUploadBodyBytes fits the largest output once base64-encoded, plus room
// for the rest of the JSON.
const maxUploadBodyBytes = outputs.MaxFileBytes/3*4 + 64<<10

func (s *Server) handleListOutputs(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	list, err := s.coord.Outputs(r.Context(), id)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, OutputsResponse{Outputs: nonNil(list), Dir: s.coord.OutputsDir(id), MaxFileBytes: outputs.MaxFileBytes})
}

func (s *Server) handleUploadOutput(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxUploadBodyBytes)
	var body UploadOutputRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeErr(w, http.StatusRequestEntityTooLarge, fmt.Errorf("outputs are limited to %d bytes", outputs.MaxFileBytes))
			return
		}
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	content, err := base64.StdEncoding.DecodeString(body.ContentBase64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Errorf("content_base64 is not valid base64: %w", err))
		return
	}
	out, err := s.coord.UploadOutput(r.Context(), r.PathValue("id"), body.Path, content)
	if err != nil {
		writeStoreOrBadReq(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, OutputResponse{Output: out})
}

// outputPath reads and checks the path query parameter.
func outputPath(w http.ResponseWriter, r *http.Request) (string, bool) {
	p, err := store.CleanOutputPath(r.URL.Query().Get("path"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return "", false
	}
	return p, true
}

func (s *Server) handleDownloadOutput(w http.ResponseWriter, r *http.Request) {
	p, ok := outputPath(w, r)
	if !ok {
		return
	}
	meta, body, err := s.coord.OutputFile(r.Context(), r.PathValue("id"), p)
	if err != nil {
		writeStoreErr(w, err)
		return
	}
	// Agents write these files, so the browser must save them rather than
	// render them on the daemon's origin.
	h := w.Header()
	h.Set("Content-Type", meta.ContentType)
	h.Set("Content-Length", strconv.Itoa(len(body)))
	h.Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", path.Base(meta.Path)))
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "sandbox; default-src 'none'")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

func (s *Server) handleDeleteOutput(w http.ResponseWriter, r *http.Request) {
	p, ok := outputPath(w, r)
	if !ok {
		return
	}
	if err := s.coord.DeleteOutput(r.Context(), r.PathValue("id"), p); err != nil {
		writeStoreErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
