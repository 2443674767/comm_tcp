package chat

import (
	"context"
	"crypto/sha256"
	"io"
	"log"
	"net/http"
	"time"
)

// Offsets are acknowledged only after appendChunk has durably stored the bytes.
// A failed metadata commit can therefore safely overwrite the uncommitted tail.
type objectStore interface {
	putMedia(context.Context, string, string, io.Reader, int64) error
	openMedia(context.Context, string) (io.ReadSeekCloser, time.Time, error)
	finishMedia(context.Context, string, bool) error
	appendChunk(context.Context, fileRecord, []byte) error
	matchesChunk(context.Context, fileRecord, int64, int, [sha256.Size]byte) (bool, error)
	finalize(context.Context, fileRecord) error
	openFile(context.Context, fileRecord) (io.ReadSeekCloser, error)
	removeFile(context.Context, fileRecord) error
}

func (s *Server) saveMedia(w http.ResponseWriter, r *http.Request, message Message, src io.Reader, size int64) {
	ctx := r.Context()
	if err := s.objects.putMedia(ctx, message.Media, message.MIME, src, size); err != nil {
		s.internalError(w, err)
		return
	}
	saved, err := s.persistMessage(message)
	if err != nil {
		// A timeout can follow a successful commit. MinIO retains the pending
		// marker so the cleaner can resolve the outcome against the database.
		s.internalError(w, err)
		return
	}
	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := s.objects.finishMedia(finishCtx, message.Media, saved.Media == message.Media); err != nil {
		// A persistent marker makes cleanup retryable without resending the message.
		log.Printf("media cleanup %s: %v", message.Media, err)
	}
	writeJSON(w, 200, saved)
}
