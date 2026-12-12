package sandbox

import (
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
)

// DefaultFileServiceProtectedOwner is the protected (service-only) storage
// identity on filesystems where the service's root writes keep uid/gid 0.
const DefaultFileServiceProtectedOwner = "0:0"

// FileServiceProtectedOwner is the explicit, deployment-configured identity
// that owns the protected hierarchy (orgs/.../generation, private, control,
// receipts and the root-idmap public policy). It is trusted deployment
// configuration, never request authority. Root-squashed exports stamp every
// object the service creates with the anonymous identity (commonly
// 65534:65534); such deployments must configure that identity explicitly
// instead of the checks guessing or widening what they accept.
type FileServiceProtectedOwner struct{ UID, GID int }

// ParseFileServiceProtectedOwner parses "uid:gid". Empty means the default
// 0:0. The public workload identity can never be the protected owner because
// compute would then own protected state.
func ParseFileServiceProtectedOwner(v string) (FileServiceProtectedOwner, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		v = DefaultFileServiceProtectedOwner
	}
	u, g, ok := strings.Cut(v, ":")
	uid, uerr := strconv.ParseUint(u, 10, 31)
	gid, gerr := strconv.ParseUint(g, 10, 31)
	if !ok || uerr != nil || gerr != nil {
		return FileServiceProtectedOwner{}, fmt.Errorf("file-service protected owner %q must be numeric uid:gid", v)
	}
	if uid == publicWorkloadUID || gid == publicWorkloadUID {
		return FileServiceProtectedOwner{}, fmt.Errorf("file-service protected owner %q must differ from the public workload identity %d", v, publicWorkloadUID)
	}
	return FileServiceProtectedOwner{UID: int(uid), GID: int(gid)}, nil
}

func (o FileServiceProtectedOwner) String() string { return fmt.Sprintf("%d:%d", o.UID, o.GID) }

// publicWorkloadUID mirrors the Linux public workload identity for portable
// validation of configuration.
const publicWorkloadUID = 1000

// The storage process serves exactly one deployment volume, so the protected
// owner is process configuration installed by NewFileService.
var protectedOwner atomic.Pointer[FileServiceProtectedOwner]

func setProtectedOwner(o FileServiceProtectedOwner) { protectedOwner.Store(&o) }
