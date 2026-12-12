package k8s

import (
	"context"

	"github.com/SAP/astonish/pkg/sandbox"
)

var _ sandbox.BotHomeDeleteBackend = (*K8sBackend)(nil)

// DeleteBotHome logically purges retained data, keeping the scoped mount root,
// owner marker and purge receipt. The durable fence is never reopened or removed.
// Only the CAS winner may submit a helper, exactly once. A crash before submission
// deliberately strands deleting: absence cannot prove a delayed create is dead.
func (b *K8sBackend) DeleteBotHome(ctx context.Context, h *sandbox.BotHomeBinding) error {
	if err := b.guardBotHomePurge(ctx, h); err != nil {
		return err
	}
	return b.botStorage.Purge(ctx, h)
}

// Linux coreutils/findutils only. No eval, recursive rm, claim-root mount or
// symlink traversal. The ledger excludes writers; nested mounts fail closed,
// including same-device bind mounts which find -xdev alone cannot detect.
const botHomePurgeScript = `set -eu
root=/mnt/astonish-bot-home
[ ! -L "$root" ] && [ -d "$root" ] || exit 1
[ ! -L "$root/.owner" ] && [ -f "$root/.owner" ] || exit 1
exec 4< "$root/.owner"
[ "$(readlink -f /proc/$$/fd/4)" = "$root/.owner" ] || exit 1
[ "$(stat -Lc %s /proc/$$/fd/4)" -eq "$(( ${#1} + 1 ))" ] || exit 1
[ "$(head -c 128 <&4)" = "$1" ] || exit 1
awk -v root="$root/" 'index($5,root)==1 {bad=1} END {exit bad}' /proc/self/mountinfo || exit 1
[ ! -L "$root/.purged" ] || exit 1
if [ -f "$root/.purged" ]; then
 [ "$(cat "$root/.purged")" = "$2" ] && [ ! -e "$root/data" ] && [ ! -L "$root/data" ] || exit 1
 exit 0
fi
[ ! -L "$root/data" ] || exit 1
if [ -e "$root/data" ]; then
 [ -d "$root/data" ] && [ "$(readlink -f "$root/data")" = "$root/data" ] || exit 1
else
 [ ! -L "$root/.purging" ] && [ -f "$root/.purging" ] && [ "$(cat "$root/.purging")" = "$2" ] || exit 1
fi
# Publish intent atomically before deletion. Interrupted invocations can safely
# resume this same operation; missing unowned scopes are never accepted.
[ ! -L "$root/.purging" ] || exit 1
if [ -e "$root/.purging" ]; then
 [ -f "$root/.purging" ] && [ "$(cat "$root/.purging")" = "$2" ] || exit 1
else
 tmp=$(mktemp "$root/.purge-XXXXXXXX")
 printf '%s\n' "$2" > "$tmp"
 sync -f "$tmp"
 mv -T "$tmp" "$root/.purging"
 sync -f "$root"
fi
if [ -d "$root/data" ]; then find -P "$root/data" -xdev -depth -delete; fi
[ ! -e "$root/data" ] && [ ! -L "$root/data" ] || exit 1
mv -T "$root/.purging" "$root/.purged"
sync -f "$root"
`
