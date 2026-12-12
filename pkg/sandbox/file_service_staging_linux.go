//go:build linux

package sandbox

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"

	"github.com/SAP/astonish/pkg/store"
	"golang.org/x/sys/unix"
)

// stageInventory is private trusted owner/resource inventory, never shared-volume
// listing. Generations with a nonterminal receipt are retained by live GC.
func stageInventory(root *os.File, g FileServiceGrant, output io.Writer) error {
	if g.Binding.BackendID != "private-content" || g.Namespace != FileServiceSessions || g.Domain != FileServiceContent {
		return ErrFileServiceDenied
	}
	parts := strings.Split(fileServiceResourcePath(g), "/")
	parent, err := homeDir(root, parts[:len(parts)-1], false)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer parent.Close()
	type generation struct {
		Generation string `json:"generation"`
		Uncertain  bool   `json:"uncertain"`
		Deleted    bool   `json:"deleted"`
	}
	var result []generation
	count := 0
	for {
		entries, e := parent.ReadDir(128)
		if e != nil && e != io.EOF {
			return e
		}
		for _, entry := range entries {
			count++
			if count > 8192 {
				return ErrFileServiceDenied
			}
			if !store.CanonicalFileStorageUUID(entry.Name()) || !entry.IsDir() {
				return ErrFileServiceDenied
			}
			if entry.Name() == g.Binding.Generation {
				continue
			}
			next := g
			next.Binding.Generation = entry.Name()
			next.Domain = FileServiceReceipts
			r, err := openFileServiceRoots(root, next, false)
			if err != nil {
				return err
			}
			item := generation{Generation: entry.Name()}
			marker, me := homeFile(r.control, "deleted")
			if marker != nil {
				marker.Close()
				item.Deleted = true
			} else if !errors.Is(me, os.ErrNotExist) {
				r.Close()
				return me
			}
			n := 0
			for {
				receipts, re := r.control.ReadDir(128)
				if re != nil && re != io.EOF {
					r.Close()
					return re
				}
				for _, receipt := range receipts {
					n++
					if n > 8192 {
						r.Close()
						return ErrFileServiceDenied
					}
					name := receipt.Name()
					if name == "deleted" || name == "resource-lock" || name == publicOwnershipMarker || strings.HasPrefix(name, "lock-") {
						continue
					}
					if id, ok := strings.CutPrefix(name, "claim-"); ok {
						// A permanent purge claim is paired with its own receipt, which
						// this loop classifies separately. A claim without a receipt is a
						// crash between claim and started receipt: never eligible for replay.
						if !store.CanonicalFileStorageUUID(id) {
							r.Close()
							return ErrFileServiceDenied
						}
						if _, ce := r.receipt(id); errors.Is(ce, os.ErrNotExist) {
							item.Uncertain = true
						} else if ce != nil {
							r.Close()
							return ce
						}
						continue
					}
					if strings.HasPrefix(name, "receipt-stage-") {
						item.Uncertain = true
						continue
					}
					if !store.CanonicalFileStorageUUID(name) {
						r.Close()
						return ErrFileServiceDenied
					}
					state, se := r.receipt(name)
					if se != nil {
						r.Close()
						return se
					}
					if state.State != FileServiceDurable && state.State != FileServiceFailed {
						item.Uncertain = true
					}
				}
				if re == io.EOF {
					break
				}
			}
			// Validate the resource-local directory itself without following links.
			var stat unix.Stat_t
			if err := unix.Fstatat(int(parent.Fd()), entry.Name(), &stat, unix.AT_SYMLINK_NOFOLLOW); err != nil || stat.Mode&unix.S_IFMT != unix.S_IFDIR {
				r.Close()
				return ErrFileServiceDenied
			}
			r.Close()
			result = append(result, item)
		}
		if e == io.EOF {
			break
		}
	}
	// Emit only after the complete bounded inventory validates.
	for _, item := range result {
		if err := json.NewEncoder(output).Encode(item); err != nil {
			return err
		}
	}
	return nil
}
