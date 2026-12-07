package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/dukerupert/hiri/internal/api"
	"github.com/dukerupert/hiri/internal/app"
	"github.com/dukerupert/hiri/internal/platform/auth"
	"github.com/dukerupert/hiri/internal/store"
)

// API writes, ported from hiri-core. Every write takes an Idempotency-Key:
// its answer is kept, in the write's own transaction, under the token and
// key, so a retry is answered from it and the write happens once; the same
// key with a different request is a 409. ?dry_run=1, on a route that takes
// it, runs the write in a transaction that is rolled back, the River jobs it
// queued (every customer email) with it, and answers what would have been
// written.

// apiWriteCall is one write request: who made it, under which key, and the
// body it carried.
type apiWriteCall struct {
	tokenID uuid.UUID
	key     string
	route   string
	hash    string
	dryRun  bool
}

// apiWork is a write's work, in the transaction it is given. It answers with
// an internal/api type, which is what api.Result admits.
type apiWork func(ctx context.Context, tx pgx.Tx) (api.Result, error)

// apiWrite answers a single-transaction write: it decodes the body into
// body (nil for a route that takes none), replays a key's kept answer, runs
// work, and keeps its answer. A dry run keeps nothing. Every failure is
// answered through Error.
func (d *Deps) apiWrite(w http.ResponseWriter, r *http.Request, body any, work apiWork) {
	if err := d.runAPIWrite(w, r, body, work); err != nil {
		Error(w, r, err)
	}
}

func (d *Deps) runAPIWrite(w http.ResponseWriter, r *http.Request, body any, work apiWork) error {
	call, replayed, err := d.beginAPIWrite(w, r, body)
	if err != nil || replayed {
		return err
	}
	ctx := r.Context()
	if call.dryRun {
		var result api.Result
		if err := store.DryRun(ctx, d.Pool, func(tx pgx.Tx) error {
			var txErr error
			result, txErr = work(ctx, tx)
			return txErr
		}); err != nil {
			return err
		}
		return writeAPIAnswer(w, true, result)
	}
	var answer []byte
	var kept *app.IdempotentAnswer
	err = store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		// The key is locked for this transaction: a retry sent while this
		// one runs waits here, then finds this one's answer.
		var txErr error
		if kept, txErr = d.APIIdempotency.Claim(ctx, tx, call.tokenID, call.key, call.route, call.hash); txErr != nil || kept != nil {
			return txErr
		}
		result, txErr := work(ctx, tx)
		if txErr != nil {
			return txErr
		}
		answer, txErr = call.keep(ctx, d, tx, result)
		return txErr
	})
	if err == nil && kept != nil {
		writeKeptAnswer(w, kept)
		return nil
	}
	if errors.Is(err, app.ErrIdempotencyKeyRace) {
		// Another request with this key kept its answer while this one ran,
		// and this one's transaction, its write with it, is gone. Answer
		// with what was kept.
		_, err = d.replayAPIWrite(w, r, call)
		return err
	}
	if err != nil {
		return err
	}
	writeAPIBody(w, answer)
	return nil
}

// beginAPIWrite reads a write's key and body, and answers a retry from its
// kept answer (replayed true). A dry run is never replayed and keeps nothing.
func (d *Deps) beginAPIWrite(w http.ResponseWriter, r *http.Request, body any) (*apiWriteCall, bool, error) {
	tok, ok := auth.APITokenFromContext(r.Context())
	if !ok {
		return nil, false, app.ErrPermissionDenied
	}
	key := r.Header.Get(api.IdempotencyKeyHeader)
	if err := checkIdempotencyKey(key); err != nil {
		return nil, false, err
	}
	raw, err := readAPIBody(r, body)
	if err != nil {
		return nil, false, err
	}
	in := apiInputsOf(r)
	sum := sha256.Sum256([]byte(in.route + "\n" + r.URL.Path + "\n" + string(raw)))
	call := &apiWriteCall{tokenID: tok.ID, key: key, route: in.route, hash: hex.EncodeToString(sum[:]), dryRun: in.dryRun}
	if call.dryRun {
		return call, false, nil
	}
	replayed, err := d.replayAPIWrite(w, r, call)
	return call, replayed, err
}

// replayAPIWrite answers call from its key's kept answer, if there is one.
func (d *Deps) replayAPIWrite(w http.ResponseWriter, r *http.Request, call *apiWriteCall) (bool, error) {
	ctx := r.Context()
	var kept *app.IdempotentAnswer
	if err := store.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		var txErr error
		kept, txErr = d.APIIdempotency.Replay(ctx, tx, call.tokenID, call.key, call.route, call.hash)
		return txErr
	}); err != nil {
		return false, err
	}
	if kept == nil {
		return false, nil
	}
	writeKeptAnswer(w, kept)
	return true, nil
}

// writeKeptAnswer answers with a key's kept answer, marked as replayed.
func writeKeptAnswer(w http.ResponseWriter, kept *app.IdempotentAnswer) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set(api.ReplayedHeader, "true")
	w.WriteHeader(kept.Status)
	w.Write(kept.Body) //nolint:errcheck
}

// keep encodes a write's answer and keeps it under the call's key, in tx.
func (c *apiWriteCall) keep(ctx context.Context, d *Deps, tx pgx.Tx, result api.Result) ([]byte, error) {
	answer, err := json.Marshal(api.WriteResult[api.Result]{DryRun: false, Result: result})
	if err != nil {
		return nil, fmt.Errorf("encode answer: %w", err)
	}
	if err := d.APIIdempotency.Record(ctx, tx, c.tokenID, c.key, c.route, c.hash, http.StatusOK, answer); err != nil {
		return nil, err
	}
	return answer, nil
}

func writeAPIAnswer(w http.ResponseWriter, dryRun bool, result api.Result) error {
	answer, err := json.Marshal(api.WriteResult[api.Result]{DryRun: dryRun, Result: result})
	if err != nil {
		return fmt.Errorf("encode answer: %w", err)
	}
	writeAPIBody(w, answer)
	return nil
}

func writeAPIBody(w http.ResponseWriter, answer []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	w.Write(append(answer, '\n')) //nolint:errcheck
}

// checkIdempotencyKey refuses a missing key, or one that is not 1 to 255
// visible ASCII characters.
func checkIdempotencyKey(key string) error {
	if key == "" {
		return badParam("a write needs an %s header", api.IdempotencyKeyHeader)
	}
	if len(key) > api.MaxIdempotencyKeyLen {
		return badParam("%s is at most %d characters", api.IdempotencyKeyHeader, api.MaxIdempotencyKeyLen)
	}
	for i := 0; i < len(key); i++ {
		if key[i] < 0x21 || key[i] > 0x7e {
			return badParam("%s is visible ASCII characters, with no spaces", api.IdempotencyKeyHeader)
		}
	}
	return nil
}

// readAPIBody reads a write's body and, when dst is not nil, decodes it:
// JSON, only the fields dst has, and nothing after it. An empty body is {}.
// A route that takes no body refuses one.
func readAPIBody(r *http.Request, dst any) ([]byte, error) {
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, &apiError{status: http.StatusRequestEntityTooLarge, msg: "the body is too large"}
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, nil
	}
	if ct := r.Header.Get("Content-Type"); ct != "" {
		if mt, _, err := mime.ParseMediaType(ct); err != nil || mt != "application/json" {
			return nil, &apiError{status: http.StatusUnsupportedMediaType, msg: "a body is application/json"}
		}
	}
	if dst == nil {
		return nil, badParam("this route takes no body")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return nil, badParam("the body: %v", err)
	}
	var rest json.RawMessage
	if err := dec.Decode(&rest); !errors.Is(err, io.EOF) {
		return nil, badParam("the body has something after its JSON")
	}
	return raw, nil
}
