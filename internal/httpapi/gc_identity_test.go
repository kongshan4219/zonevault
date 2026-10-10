package httpapi

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestGCIdentityErrorsStopBeforeStreaming(t *testing.T) {
	for _, sqlFailure := range []bool{false, true} {
		t.Run(map[bool]string{false: "missing-identity", true: "query-failure"}[sqlFailure], func(t *testing.T) {
			db, prefix := newFixture(t)
			insertUser(t, db, prefix, "admin", "correct horse", withAdmin())
			s := newFileTestServer(t, db, prefix, epoch)
			cookie := loginAndGetCookie(t, s, "admin", "correct horse")
			if rec := doMultipartUpload(t, s, cookie, "", "protected.bin", strings.Repeat("a", 4096)); rec.Code != 202 {
				t.Fatal(rec.Body.String())
			}
			drainQueue(t, s)
			response := mustFindFileByName(t, s, cookie, "protected.bin")
			session, authErr := s.Auth.CheckSession(testCtx(t), cookie.Value)
			if authErr != nil {
				t.Fatal(authErr)
			}
			node, nodeErr := s.Files.Get(testCtx(t), session.UserID, response.ID)
			if nodeErr != nil {
				t.Fatal(nodeErr)
			}
			loc, _, _, err := s.ZoneWrite.ResolveContent(testCtx(t), *node.ContentID)
			if err != nil {
				t.Fatal(err)
			}
			source := filepath.Join(loc.MountPoint, "seq", strconv.FormatUint(loc.Segments[0].Zone, 10))
			before, err := os.ReadFile(source)
			if err != nil {
				t.Fatal(err)
			}
			code, status := "GC_UNSAFE_CONTENT_IDENTITY", http.StatusConflict
			if sqlFailure {
				if _, err := db.ExecContext(testCtx(t), "ALTER TABLE `"+prefix+"devices` RENAME TO `"+prefix+"devices_hidden`"); err != nil {
					t.Fatal(err)
				}
				defer db.ExecContext(testCtx(t), "ALTER TABLE `"+prefix+"devices_hidden` RENAME TO `"+prefix+"devices`")
				code, status = "GC_INTEGRITY_CHECK_FAILED", http.StatusInternalServerError
			} else {
				if _, err := db.ExecContext(testCtx(t), "DELETE FROM `"+prefix+"devices`"); err != nil {
					t.Fatal(err)
				}
			}
			for _, endpoint := range []struct {
				method, path, body string
				handler            http.HandlerFunc
			}{
				{"GET", "/api/v1/admin/gc/deep/candidates?threshold=50", "", s.handleDeepGCCandidates},
				{"POST", "/api/v1/admin/gc/deep/run", `{"threshold":50,"count":1}`, s.handleRunDeepGC},
				{"POST", "/api/v1/admin/gc/run", "", s.handleRunGC},
			} {
				rec := doAdminRequest(t, s, endpoint.handler, endpoint.method, endpoint.path, cookie, endpoint.body, "")
				if rec.Code != status || !strings.Contains(rec.Body.String(), code) || strings.Contains(rec.Header().Get("Content-Type"), "ndjson") {
					t.Errorf("%s: status=%d body=%s", endpoint.path, rec.Code, rec.Body.String())
				}
				after, err := os.ReadFile(source)
				if err != nil || !bytes.Equal(before, after) {
					t.Fatalf("source changed: %v", err)
				}
				var n int
				if err := db.QueryRowContext(testCtx(t), "SELECT count(*) FROM `"+prefix+"zone_contents` WHERE id=?", node.ContentID[:]).Scan(&n); err != nil || n != 1 {
					t.Fatalf("ledger changed: %d %v", n, err)
				}
			}
		})
	}
}
