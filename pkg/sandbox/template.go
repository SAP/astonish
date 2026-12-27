package sandbox

import (
	"fmt"
	"sort"
	"strings"
)

// DefaultBaseImage is the default image used for the @base template.
const DefaultBaseImage = "ubuntu/24.04"

// Pinned third-party installers for the core tools. Every download is
// verified against a sha256 recorded here; a mismatch fails the install
// step (sha256sum -c exits non-zero) instead of running unverified code.
const (
	// uvVersion is the astral-sh/uv release installed into /usr/local/bin.
	uvVersion = "0.14.0"
	// nodeSourceMajor is the Node.js major line served by the NodeSource repo.
	nodeSourceMajor = "22"
	// nodeSourceKeyURL is the NodeSource apt repository signing key.
	nodeSourceKeyURL = "https://deb.nodesource.com/gpgkey/nodesource-repo.gpg.key"
	// nodeSourceKeySHA256 pins nodeSourceKeyURL's content. If NodeSource
	// rotates its key the image build fails at this check (by design): fetch
	// the new key, verify it against NodeSource's announcement, update this
	// value and run `make sandbox-base-tools`.
	nodeSourceKeySHA256 = "b42e0321dabdc24e892115da705cf061167eac12a317f23d329862d0aa0a271d"
)

// uvSHA256 maps `uname -m` to the sha256 of
// uv-<arch>-unknown-linux-gnu.tar.gz for uvVersion.
var uvSHA256 = map[string]string{
	"x86_64":  "5ef099434875a9c9178db4c6d058b829f9b0619aaf9258ee38dec848acc216b9",
	"aarch64": "8c02faed8eca1fba99194a9ee56c4795ff78d894bb28559cc2898257d7a88fef",
}

// uvInstallCommand returns a POSIX sh script that installs the pinned uv
// release for the runtime architecture into /usr/local/bin (uv, uvx), with
// /root/.local/bin symlinks for callers that still use the old installer path.
func uvInstallCommand() string {
	arches := make([]string, 0, len(uvSHA256))
	for a := range uvSHA256 {
		arches = append(arches, a)
	}
	sort.Strings(arches)
	var cases strings.Builder
	for _, a := range arches {
		fmt.Fprintf(&cases, "  %s) t=%s-unknown-linux-gnu; s=%s ;;\n", a, a, uvSHA256[a])
	}
	return fmt.Sprintf(`set -e
case "$(uname -m)" in
%s  *) echo "uv: unsupported architecture $(uname -m)" >&2; exit 1 ;;
esac
f=uv-$t.tar.gz
curl -fsSL -o /tmp/$f https://github.com/astral-sh/uv/releases/download/%s/$f
echo "$s  /tmp/$f" | sha256sum -c -
tar -xzf /tmp/$f -C /tmp
install -m 0755 /tmp/uv-$t/uv /tmp/uv-$t/uvx /usr/local/bin/
mkdir -p /root/.local/bin
ln -sf /usr/local/bin/uv /root/.local/bin/uv
ln -sf /usr/local/bin/uvx /root/.local/bin/uvx
rm -rf /tmp/$f /tmp/uv-$t
uv --version`, cases.String(), uvVersion)
}

// nodeSourceRepoCommand returns a POSIX sh script that configures the
// NodeSource apt repository with the pinned, sha256-verified signing key.
func nodeSourceRepoCommand() string {
	return fmt.Sprintf(`set -e
mkdir -p /etc/apt/keyrings
curl -fsSL -o /tmp/nodesource-repo.gpg.key %s
echo '%s  /tmp/nodesource-repo.gpg.key' | sha256sum -c -
gpg --batch --yes --dearmor -o /etc/apt/keyrings/nodesource.gpg /tmp/nodesource-repo.gpg.key
rm -f /tmp/nodesource-repo.gpg.key
echo 'deb [signed-by=/etc/apt/keyrings/nodesource.gpg] https://deb.nodesource.com/node_%s.x nodistro main' > /etc/apt/sources.list.d/nodesource.list
printf 'Package: nodejs\nPin: origin deb.nodesource.com\nPin-Priority: 600\n' > /etc/apt/preferences.d/nodejs
apt-get update`, nodeSourceKeyURL, nodeSourceKeySHA256, nodeSourceMajor)
}

// OverlaySentinelPath is a file written into the template during setup.
// Its presence inside a running container verifies the overlay template layer
// is properly mounted. If missing, the overlay is stale or broken.
const OverlaySentinelPath = "/etc/astonish-overlay-ok"

// BaseImageMarkerPath records, inside the astonish-sandbox-base image (and so
// in a @base seeded from it), the base configuration the image already
// installs. Its absence means a minimal image: @base must be built.
const BaseImageMarkerPath = "/etc/astonish-base-image.json"

// CoreTools are the tools installed in the @base template during setup.
var CoreTools = []string{
	"git",
	"curl",
	"wget",
	"jq",
	"unzip",
	"build-essential",
	"socat",
	"ripgrep",
	"docker.io",
}

// CoreToolInstallCommands returns the commands to install core tools in a template.
// These run inside the container after creation. Docker is included as a core
// tool because it's required for containerized MCP servers (stdio transport).
func CoreToolInstallCommands() [][]string {
	return [][]string{
		// Enable the 'universe' component on Ubuntu (Noble). Many packages
		// needed by KasmVNC (libswitch-perl, libhash-merge-simple-perl, etc.)
		// live in universe, which is not enabled by default in Incus base images.
		// This is a safe no-op on Debian (file does not exist → both commands
		// fail → || true).
		{"sh", "-c", "grep -q 'Components:.*universe' /etc/apt/sources.list.d/ubuntu.sources 2>/dev/null || sed -i '/^Components:/ s/$/ universe/' /etc/apt/sources.list.d/ubuntu.sources 2>/dev/null || true"},
		{"apt-get", "update"},
		{"apt-get", "install", "-y",
			"git", "curl", "wget", "jq", "unzip", "build-essential",
			"python3", "python3-pip", "python3-venv",
			// poppler-utils (pdftotext) and python3-jsonschema — PDF text and
			// JSON-schema validation for Bot and Code Cloud agents
			"poppler-utils", "python3-jsonschema",
			"ca-certificates", "gnupg",
			// socat — required for exec-based TCP tunneling to container services
			// (browser CDP, VNC proxy, sandbox HTTP proxy)
			"socat",
			// ffmpeg — standard multimedia tool (browser session recording, media processing)
			"ffmpeg",
			// ripgrep — fast code search used by grep_search and find_files tools
			"ripgrep",
			// Docker runtime (daemon + CLI + containerd) — required for
			// containerized MCP servers and Docker-based workflows
			"docker.io",
		},
		// Remove apparmor — cannot work inside nested LXC containers
		// and blocks Docker from starting containers
		{"apt-get", "remove", "-y", "apparmor"},
		// Install Node.js from the NodeSource apt repository, trusting only
		// the pinned (sha256-verified) repository signing key.
		{"sh", "-c", nodeSourceRepoCommand()},
		{"apt-get", "install", "-y", "nodejs"},
		// Install uv (Python package manager) — provides uvx. Pinned
		// release tarball, sha256-verified, into /usr/local/bin.
		{"sh", "-c", uvInstallCommand()},
		// Write sentinel file used by container health checks to verify the
		// template layer is visible through the overlay. If this file is
		// missing at runtime, the overlay mount is stale or broken.
		{"sh", "-c", "echo 'astonish-template-ready' > /etc/astonish-overlay-ok"},
		// Clean up apt cache
		{"apt-get", "clean"},
		// Use sh -c so the shell expands the glob (shellJoin would single-quote
		// the * and turn this into a literal filename match).
		{"sh", "-c", "rm -rf /var/lib/apt/lists/*"},
	}
}

// OptionalTool describes an optional tool that can be installed into the base template.
type OptionalTool struct {
	// ID is the unique identifier for this tool (used in BaseTemplateOptions).
	ID string
	// Name is the display name shown in the setup prompt.
	Name string
	// Description is a short explanation of what the tool does and why it's useful.
	Description string
	// URL is a link to the tool's homepage or docs.
	URL string
	// InstallCommands returns the commands to install this tool inside a container.
	InstallCommands func() [][]string
	// Recommended indicates this tool should be pre-selected / promoted during setup.
	Recommended bool
	// RequiresNesting indicates this tool needs security.nesting=true on containers
	// (e.g., Docker daemon needs to create its own namespaces and cgroups).
	RequiresNesting bool
}

// OptionalTools returns the catalog of optional tools available for installation
// into the base template. The order here is the order they are presented.
// Note: Docker is NOT optional — it's installed as a core tool because it's
// required for containerized MCP servers (stdio transport).
// Currently empty; the catalog remains so install UX can grow without rewiring.
func OptionalTools() []OptionalTool {
	return nil
}

// BaseTemplateOptions configures which optional tools to install in the base template.
type BaseTemplateOptions struct {
	// InstallTools maps optional tool IDs to true if they should be installed.
	InstallTools map[string]bool

	// BrowserEngine is the detected browser engine ("default",
	// "custom", "remote"). When set to "default", browser packages (Chromium, KasmVNC,
	// socat, X11 deps) are included in the base template. Empty or incompatible
	// engines skip browser installation — the browser runs on the host instead.
	BrowserEngine string

	// ProgressFunc, when non-nil, receives progress messages instead of
	// printing them to stdout. This allows callers (e.g. API handlers)
	// to stream progress to clients.
	ProgressFunc func(string)
}

// DefaultBaseTemplateOptions returns options with no optional tools selected.
func DefaultBaseTemplateOptions() BaseTemplateOptions {
	return BaseTemplateOptions{
		InstallTools: make(map[string]bool),
	}
}

// BinaryDestPath is where the astonish binary is placed inside templates/containers.
const BinaryDestPath = "/usr/local/bin/astonish"

// TreeSitterLibraryDestPath is where code intelligence loads its native parser.
const TreeSitterLibraryDestPath = "/usr/lib/astonish/libastonish-treesitter.so"
