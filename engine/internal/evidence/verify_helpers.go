// verify_helpers.go contains the small I/O helpers used by
// verify.go's VerifyReport population. Kept separate from
// verify.go so the verify.go file stays focused on the high-level
// verification logic, and from zip.go so we don't bloat the
// exporter with verifier-side code.
//
// The functions here are intentionally minimal: each one does one
// job and returns an error. verify.go's populateCountsAndHashes
// treats errors as "best-effort", so a partial failure (e.g. we
// can read events.jsonld but not sm3_chain.txt) just leaves the
// corresponding report fields zero rather than failing the whole
// verify run.

package evidence

import (
	"archive/zip"
	"encoding/json"
	"fmt"
	"os"

	"github.com/fsm-warden/engine/internal/ingest"
)

// statFile returns the FileInfo for path, or an error.
func statFile(path string) (os.FileInfo, error) {
	return os.Stat(path)
}

// openZip is a thin wrapper around zip.OpenReader. Returning the
// *zip.ReadCloser directly avoids leaking the zip-internal type
// into the public API surface.
func openZip(path string) (*zip.ReadCloser, error) {
	return zip.OpenReader(path)
}

// readAllFromZip reads the contents of every canonical file in zr
// into a name→bytes map. Files that fail to open or read are
// omitted (the caller treats missing fields as best-effort).
func readAllFromZip(zr *zip.ReadCloser) map[string][]byte {
	contents := make(map[string][]byte, 4)
	if zr == nil {
		return contents
	}
	for _, f := range zr.File {
		switch f.Name {
		case ZipEventsFile, ZipPDFFile, ZipChainFile, ZipMetadataFile:
			rc, err := f.Open()
			if err != nil {
				continue
			}
			buf := make([]byte, 0, f.UncompressedSize64)
			tmp := make([]byte, 4096)
			for {
				n, rerr := rc.Read(tmp)
				if n > 0 {
					buf = append(buf, tmp[:n]...)
				}
				if rerr != nil {
					break
				}
			}
			rc.Close()
			contents[f.Name] = buf
		}
	}
	return contents
}

// readEventsJSONLD parses the canonical events.jsonld back into a
// list of ingest.Event. We reuse the same JSON-LD 1.1 walk as the
// chain verifier so the recovered events are byte-equivalent to
// what the chain was computed over (modulo the canonical-input
// round-trip caveat documented in zip.go).
func readEventsJSONLD(b []byte) ([]ingest.Event, error) {
	if len(b) == 0 {
		return nil, fmt.Errorf("empty events.jsonld")
	}
	events, _, _, err := evidenceFromJSONLD(b)
	return events, err
}


// readMetadata parses the canonical metadata.json back into a
// metadataJSON struct. The on-disk schema is a subset of Evidence
// (header fields only) so we use the dedicated struct rather than
// the full Evidence type.
func readMetadata(b []byte) (metadataJSON, error) {
	var meta metadataJSON
	if len(b) == 0 {
		return meta, fmt.Errorf("empty metadata.json")
	}
	if err := json.Unmarshal(b, &meta); err != nil {
		return meta, fmt.Errorf("parse metadata: %w", err)
	}
	return meta, nil
}

// keep ingest import alive for symmetry with future helpers that
// will need to re-marshal events (the function above already does
// it indirectly through evidenceFromJSONLD).
var _ = ingest.DomainTransfusion
