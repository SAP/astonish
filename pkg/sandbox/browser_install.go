package sandbox

import (
	"fmt"
	"strings"
)

// browserTempGCCMarker marks a gcc installed only to build the arm64 shim.
const browserTempGCCMarker = "/tmp/.astonish-shim-gcc"

// kasmvncConfigYAML returns the KasmVNC config written into browsersandboxes.
//
// When desktop.allow_resize is false (and -AcceptSetDesktopSize 0), KasmVNC
// locks to desktop.resolution — package defaults are 1024×768. Width/height
// must match the intended viewport (and -geometry), not those defaults.
func kasmvncConfigYAML(width, height int) string {
	if width <= 0 {
		width = 1920
	}
	if height <= 0 {
		height = 1080
	}
	return fmt.Sprintf(`network:
  protocol: http
  interface: 0.0.0.0
  use_ipv4: true
  use_ipv6: false
  ssl:
    require_ssl: false
    pem_certificate: /home/browser/.vnc/snakeoil.pem
    pem_key: /home/browser/.vnc/snakeoil.key
desktop:
  allow_resize: false
  resolution:
    width: %d
    height: %d
user_session:
  concurrent_connections_prompt: false
logging:
  log_writer_name: all
  log_dest: logfile
  level: 30
command_line:
  prompt: false
`, width, height)
}

// Browser container constants.
const (
	// DefaultKasmVNCPort is the default port KasmVNC listens on inside the container.
	DefaultKasmVNCPort = 6901
	// kasmVNCDisplay is the X11 display number used by KasmVNC. The websocket
	// port is kasmVNCPort + (display * 100) = 6901 for display :0.
	kasmVNCDisplay = "0"
	// DefaultCDPPort is the port exposed by the socat bridge inside the container.
	// Chromium's --remote-debugging-port binds to 127.0.0.1 only (ignores
	// --remote-debugging-address=0.0.0.0 since M91+). We use socat to forward
	// from 0.0.0.0:DefaultCDPPort to 127.0.0.1:internalCDPPort, which makes
	// the DevTools endpoint accessible from outside the container.
	DefaultCDPPort = 9222
	// internalCDPPort is the Chromium DevTools port inside the container. Set to
	// 9223 to avoid clashing with the socat bridge on 9222. Chromium listens on
	// this port (localhost only — see DefaultCDPPort comment above for why that's
	// not the full browser) and always binds DevTools to 127.0.0.1. We use socat
	// to forward from 0.0.0.0:DefaultCDPPort to 127.0.0.1:internalCDPPort.
	internalCDPPort = 9223
	// BrowserProfileMountPath is the Chromium profile dir inside containers.
	BrowserProfileMountPath = "/home/browser/.config/chromium"

	// kasmVNCVersion is the KasmVNC release version to install.
	kasmVNCVersion = "1.4.0"
)

// kasmVNCSHA256 pins the sha256 of every KasmVNC release .deb that
// BrowserContainerInstallCommands can render, keyed by filename.
var kasmVNCSHA256 = map[string]string{
	"kasmvncserver_bookworm_1.4.0_amd64.deb": "a059b9db8d93a7d8bb753e9cf2b119b132c8cf0d832b549a1287b81be68e956a",
	"kasmvncserver_bookworm_1.4.0_arm64.deb": "8e2e7abdde000587fc1d07437db2c71339134b351a166bbeaf12aab59f910dae",
	"kasmvncserver_noble_1.4.0_amd64.deb":    "12bac6014149c5fdee75f0d403785aaa3e5dd4ea222de73253a5d4181bc9567e",
	"kasmvncserver_noble_1.4.0_arm64.deb":    "120d9462cb5e917cad91a23f6cb0b780c06f701def40e900b29f996979200638",
}

// kasmVNCDebName is the release asset name for a distro suffix and deb arch.
func kasmVNCDebName(suffix, debArch string) string {
	return fmt.Sprintf("kasmvncserver_%s_%s_%s.deb", suffix, kasmVNCVersion, debArch)
}

// LinuxDistro identifies the Linux distribution of the container's base image,
// which determines package names, repository setup, and KasmVNC .deb variant
// for the browser stack installation.
type LinuxDistro string

const (
	// DistroUbuntuNoble is Ubuntu 24.04 LTS (noble).
	DistroUbuntuNoble LinuxDistro = "ubuntu-noble"
	// DistroDebianBookworm is Debian 12 (bookworm). Used by the K8s sandbox-base
	// image (docker/sandbox-base/Dockerfile: FROM debian:bookworm-slim).
	DistroDebianBookworm LinuxDistro = "debian-bookworm"
)

// browserDeps holds distro-specific package names and configuration for the
// browser container install.
type browserDeps struct {
	libasound     string // ALSA library package name
	libglib       string // GLib/GObject package name
	libjpegTurbo  string // libjpeg-turbo package name (KasmVNC dep)
	kasmVNCSuffix string // distro suffix in KasmVNC .deb filename
	useXtradebPPA bool   // whether to use xtradeb PPA for Chromium
}

// depsFor returns the distro-specific package names and flags.
func depsFor(distro LinuxDistro) browserDeps {
	switch distro {
	case DistroDebianBookworm:
		return browserDeps{
			libasound:     "libasound2",
			libglib:       "libglib2.0-0",
			libjpegTurbo:  "libjpeg62-turbo",
			kasmVNCSuffix: "bookworm",
			useXtradebPPA: false, // Debian ships native chromium .debs
		}
	default: // DistroUbuntuNoble
		return browserDeps{
			libasound:     "libasound2t64",
			libglib:       "libglib2.0-0t64",
			libjpegTurbo:  "libjpeg-turbo8",
			kasmVNCSuffix: "noble",
			useXtradebPPA: true, // Ubuntu 24.04 chromium is snap-only
		}
	}
}

// BrowserContainerConfig controls browser runtime configuration inside a container.
type BrowserContainerConfig struct {
	// ViewportWidth is the browser viewport width in pixels. Default: 1920.
	ViewportWidth int
	// ViewportHeight is the browser viewport height in pixels. Default: 1080.
	ViewportHeight int
	// KasmVNCPort is the port KasmVNC listens on. Default: 6901.
	KasmVNCPort int
	// KasmVNCPassword is the VNC password. Empty = auto-generated.
	KasmVNCPassword string
	// Proxy is the HTTP/SOCKS proxy for browser traffic. Empty = direct.
	Proxy string

	// ChromePath is the host-side path to the browser binary. Used to detect
	// the browser engine. Empty = default (apt Chromium).
	ChromePath string
}

// DetectBrowserEngine determines which browser engine is configured based on
// the BrowserContainerConfig fields. Returns "default" or "custom". Only "default" are supported in
// containers; "custom" and "remote" must fall back to host mode.
func DetectBrowserEngine(cfg BrowserContainerConfig) string {
	if cfg.ChromePath == "" {
		return "default"
	}
	return "custom"
}

// IsContainerCompatibleEngine returns true if the detected engine can run
// inside a container. Custom and remote engines are not supported because
// the host binary may be macOS/Windows and cannot run in a Linux container.
func IsContainerCompatibleEngine(engine string) bool {
	return engine == "default"
}

// hwcapMaskShimSource is compiled into /usr/lib/hwcap_mask.so on aarch64.
// getauxval must not call dlsym: under ld.so.preload that is a SIGSEGV.
const hwcapMaskShimSource = `
#define _GNU_SOURCE
#include <sys/auxv.h>
#include <fcntl.h>
#include <unistd.h>

/* Safe HWCAP bits to keep (ARMv8.0 baseline + common extensions):
 *   FP, ASIMD, EVTSTRM, AES, PMULL, SHA1, SHA2, CRC32, ATOMICS,
 *   FPHP, ASIMDHP, CPUID, ASIMDRDM, JSCVT, FCMA, LRCPC, DCPOP,
 *   SHA3, ASIMDDP, SHA512, ASIMDFHM, DIT, USCAT, ILRCPC, FLAGM, SB
 * Masked out: SVE(22), SSBS(28), PACA(30), PACG(31), and bits 32+
 */
#define HWCAP_SAFE_MASK  0x2FBFFFFFul

/* Safe HWCAP2 bits: DCPODP(0), FLAGM2(7), FRINT(8), I8MM(13)
 * Masked out: SVE2, all SVE* variants, BF16, BTI, MTE, SME, SME2, etc.
 */
#define HWCAP2_SAFE_MASK 0x2181ul
#define AUXV_MAX 64

static unsigned long aux_type[AUXV_MAX];
static unsigned long aux_val[AUXV_MAX];
static int aux_n;
static int aux_ready;

static void load_auxv(void)
{
    unsigned long buf[AUXV_MAX * 2];
    ssize_t n;
    int fd, i, nwords;

    if (aux_ready)
        return;
    fd = open("/proc/self/auxv", O_RDONLY);
    if (fd < 0)
        return;
    n = read(fd, buf, sizeof(buf));
    close(fd);
    if (n < (ssize_t)(2 * sizeof(unsigned long)))
        return;
    nwords = (int)(n / (ssize_t)sizeof(unsigned long));
    for (i = 0; i + 1 < nwords && aux_n < AUXV_MAX; i += 2) {
        if (buf[i] == AT_NULL)
            break;
        aux_type[aux_n] = buf[i];
        aux_val[aux_n] = buf[i + 1];
        aux_n++;
    }
    aux_ready = 1;
}

__attribute__((constructor))
static void hwcap_mask_init(void)
{
    load_auxv();
}

unsigned long getauxval(unsigned long type)
{
    int i;
    unsigned long val = 0;
    int found = 0;

    if (!aux_ready)
        load_auxv();
    for (i = 0; i < aux_n; i++) {
        if (aux_type[i] == type) {
            val = aux_val[i];
            found = 1;
            break;
        }
    }
    if (!found)
        return 0;
    if (type == AT_HWCAP)
        return val & HWCAP_SAFE_MASK;
    if (type == AT_HWCAP2)
        return val & HWCAP2_SAFE_MASK;
    return val;
}
`

// BrowserContainerInstallCommands returns the commands to install the browser
// engine and KasmVNC inside a container template. The commands are engine-aware:
// "default" installs Chromium (from xtradeb PPA on Ubuntu noble, or from
// native repos on Debian bookworm). Only the default engine is supported.
//
// The arch parameter is the container architecture ("x86_64" or "aarch64")
// and is used to select the correct KasmVNC .deb for the platform.
//
// The distro parameter selects distro-specific package names and repository
// configuration. Docker OverlayFS and K8s sandbox-base use DistroDebianBookworm. Key differences:
//   - ALSA library: libasound2t64 (noble) vs libasound2 (bookworm)
//   - GLib/GObject: libglib2.0-0t64 (noble) vs libglib2.0-0 (bookworm)
//   - libjpeg-turbo: libjpeg-turbo8 (noble) vs libjpeg62-turbo (bookworm)
//   - KasmVNC .deb: kasmvncserver_noble_*.deb vs kasmvncserver_bookworm_*.deb
//   - Chromium source: xtradeb PPA (noble) vs native apt (bookworm)
//
// Common packages (X11 deps, fonts, KasmVNC, browser user) are shared across
// all engines.
func BrowserContainerInstallCommands(engine, arch string, distro LinuxDistro) [][]string {
	if !IsContainerCompatibleEngine(engine) {
		return nil
	}
	deps := depsFor(distro)

	// Common: apt update
	cmds := [][]string{
		{"apt-get", "update"},
	}

	// Engine-specific packages
	// Chromium install (method depends on distro)
	if deps.useXtradebPPA {
		// Ubuntu 24.04's chromium-browser package is a snap transitional shim
		// that triggers `snap install chromium`. Snap does not work inside
		// unprivileged LXC containers (requires squashfs mounts and AppArmor
		// confinement), causing the install to hang indefinitely.
		//
		// The xtradeb/apps PPA provides native Chromium .deb packages for both
		// amd64 and arm64. We use the PPA so apt auto-selects the correct
		// architecture — critical for Apple Silicon Macs where Docker+Incus
		// runs arm64 containers.
		//
		// After adding the PPA, apt-get update may fail with exit code 100
		// due to AppStream metadata (dep11/Components) download errors during
		// Ubuntu mirror syncs. These errors are non-fatal for package
		// installation, so we tolerate them with "|| true".
		cmds = append(cmds,
			// Install add-apt-repository tool + shared deps
			[]string{"apt-get", "install", "-y",
				"software-properties-common",
				// Chromium shared deps
				"fonts-liberation", "fonts-noto-color-emoji",
				"xdg-utils", deps.libglib, "libnss3", "libatk-bridge2.0-0",
				"libx11-xcb1", "libxcomposite1", "libxrandr2",
				"libgbm1", deps.libasound,
				// KasmVNC dependencies
				deps.libjpegTurbo, "libwebp-dev", "libssl3",
				"xfonts-base", "xfonts-75dpi", "xfonts-100dpi",
				"x11-xserver-utils",
				"x11-utils", // xdpyinfo for recording display probe
				// openssl for generating the KasmVNC snakeoil cert directly into
				// /home/browser/.vnc/ (avoids unprivileged container chmod restrictions
				// on /etc/ssl/private/).
				"openssl",
				// CDP port forwarding (Chromium binds DevTools to loopback only)
				"socat",
				// Session recording (ffmpeg x11grab of the KasmVNC display)
				"ffmpeg",
				// Utilities
				"wget", "ca-certificates",
			},
			// Add PPA with native Chromium .deb packages (amd64 + arm64)
			[]string{"add-apt-repository", "-y", "ppa:xtradeb/apps"},
			// Refresh package lists. Tolerate AppStream metadata errors (dep11
			// Components download failures during mirror syncs) — these don't
			// affect package installation. The "|| true" prevents exit code 100
			// from aborting the template creation.
			[]string{"sh", "-c", "apt-get update || true"},
			// Install Chromium (apt auto-selects the correct architecture)
			[]string{"apt-get", "install", "-y", "chromium"},
		)
	} else {
		// Debian bookworm ships native Chromium .deb packages (no snap, no
		// PPA needed). Install shared deps + chromium in one step.
		cmds = append(cmds,
			[]string{"apt-get", "install", "-y",
				// Chromium (native .deb on Debian)
				"chromium",
				// Chromium shared deps (listed explicitly for consistency
				// with the Ubuntu path, even though apt would pull most in)
				"fonts-liberation", "fonts-noto-color-emoji",
				"xdg-utils", deps.libglib, "libnss3", "libatk-bridge2.0-0",
				"libx11-xcb1", "libxcomposite1", "libxrandr2",
				"libgbm1", deps.libasound,
				// KasmVNC dependencies
				deps.libjpegTurbo, "libwebp-dev", "libssl3",
				"xfonts-base", "xfonts-75dpi", "xfonts-100dpi",
				"x11-xserver-utils",
				"x11-utils", // xdpyinfo for recording display probe
				// openssl for generating the KasmVNC snakeoil cert directly into
				// /home/browser/.vnc/ (avoids unprivileged container chmod restrictions
				// on /etc/ssl/private/).
				"openssl",
				// CDP port forwarding (Chromium binds DevTools to loopback only)
				"socat",
				// Session recording (ffmpeg x11grab of the KasmVNC display)
				"ffmpeg",
				// Utilities
				"wget", "ca-certificates",
			},
		)
	}

	// Common: create browser user (KasmVNC cannot run as root).
	// Use "id" guard to make this idempotent — the user may already exist
	// when re-configuring an existing @base template.
	cmds = append(cmds,
		[]string{"sh", "-c", "id browser >/dev/null 2>&1 || useradd -m -s /bin/bash browser"},
	)

	// Map Incus server architecture to Debian package architecture.
	// Incus returns "x86_64" or "aarch64"; .deb filenames use "amd64" or "arm64".
	debArch := "amd64"
	if arch == "aarch64" {
		debArch = "arm64"
	}

	// Common: install KasmVNC from release deb (distro-specific .deb).
	// Use apt-get install with the .deb path (not dpkg) — this resolves and
	// installs transitive dependencies in a single step. The dpkg + apt-get -f
	// pattern silently removes the package on Docker+Incus when deps fail.
	kasmDeb := kasmVNCDebName(deps.kasmVNCSuffix, debArch)
	kasmURL := fmt.Sprintf(
		"https://github.com/kasmtech/KasmVNC/releases/download/v%s/%s",
		kasmVNCVersion, kasmDeb,
	)
	kasmSHA, ok := kasmVNCSHA256[kasmDeb]
	kasmVerify := []string{"sh", "-c", fmt.Sprintf("echo '%s  /tmp/kasmvnc.deb' | sha256sum -c -", kasmSHA)}
	if !ok {
		// No pinned checksum for this distro/arch: fail the build loudly
		// rather than installing an unverified package.
		kasmVerify = []string{"sh", "-c", fmt.Sprintf("echo 'no pinned sha256 for %s; refusing to install unverified KasmVNC' >&2; exit 1", kasmDeb)}
	}
	cmds = append(cmds,
		// Download the KasmVNC .deb (architecture-aware)
		[]string{"wget", "-q", "-O", "/tmp/kasmvnc.deb", kasmURL},
		// Verify the pinned sha256 before installing (fails on mismatch)
		kasmVerify,
		// Install with apt-get which resolves deps properly (requires apt 1.1+, Ubuntu 24.04 has 2.7+)
		[]string{"apt-get", "install", "-y", "/tmp/kasmvnc.deb"},
		// Clean up the .deb
		[]string{"rm", "-f", "/tmp/kasmvnc.deb"},
		// Create the browser user's .vnc directory (owned by the browser user)
		// BEFORE generating the cert. This directory is writable by us and
		// survives into session containers.
		[]string{"install", "-d", "-o", "browser", "-g", "browser", "-m", "755", "/home/browser/.vnc"},
		// Generate a self-signed cert directly into the user-owned .vnc
		// directory. We never touch /etc/ssl/private because in unprivileged
		// Incus containers (Docker+Incus on macOS, and some native setups)
		// the directory lives on a lower overlayfs layer and chmod/chown
		// fails with "Operation not permitted".
		//
		// KasmVNC validates that its configured cert files exist at startup
		// even when require_ssl=false. Pointing it at user-owned files in
		// /home/browser/.vnc/ makes this work reliably in all container modes.
		// The cert is never actually used for TLS (the exec tunnel terminates
		// TLS before it reaches the container).
		[]string{"sh", "-c",
			`openssl req -x509 -newkey rsa:2048 ` +
				`-keyout /home/browser/.vnc/snakeoil.key ` +
				`-out /home/browser/.vnc/snakeoil.pem ` +
				`-days 3650 -nodes -subj '/CN=localhost' 2>/dev/null && ` +
				`chown browser:browser /home/browser/.vnc/snakeoil.key /home/browser/.vnc/snakeoil.pem && ` +
				`chmod 600 /home/browser/.vnc/snakeoil.key`,
		},
	)

	// Common: configure KasmVNC for headed/non-interactive operation.
	// KasmVNC has several interactive prompts that hang ExecSimple (which has
	// no stdin): (1) user creation prompt, (2) desktop environment selection.
	// We pre-create all required files to skip these prompts entirely.
	//
	// All config file operations run as root (not via su/runuser) because in
	// unprivileged LXC containers on Docker+Incus, the UID shift applied by
	// ShiftTemplateRootfs makes /home/browser owned by nobody:nogroup from
	// the perspective of non-mapped users. We create files as root and set
	// ownership explicitly with chown.
	cmds = append(cmds,
		// Write kasmvnc.yaml with SSL disabled (TLS is terminated by the
		// astonish exec tunnel) and explicit paths to the user-owned cert
		// we just generated. This is the key change that makes base template
		// builds succeed on unprivileged Incus (Apple Silicon + Docker).
		[]string{"sh", "-c", fmt.Sprintf(`cat > /home/browser/.vnc/kasmvnc.yaml << 'KASMCFG'
%s
KASMCFG
chown browser:browser /home/browser/.vnc/kasmvnc.yaml`, kasmvncConfigYAML(1920, 1080))},
		// Create a minimal xstartup that just keeps the X session alive.
		// We don't need a desktop environment — KasmVNC's X server provides
		// the display, and the headed browser is controlled via CDP.
		// For handoff we just need a window manager so the user can interact.
		[]string{"sh", "-c", `cat > /home/browser/.vnc/xstartup << 'XSTARTUP'
#!/bin/bash
# Minimal session: just keep the X server alive.
# The browser is controlled via CDP; KasmVNC provides visual access only.
exec sleep infinity
XSTARTUP
chmod +x /home/browser/.vnc/xstartup
chown browser:browser /home/browser/.vnc/xstartup`},
		// Mark desktop environment as already selected (skips select-de.sh prompt)
		[]string{"sh", "-c", "touch /home/browser/.vnc/.de-was-selected && chown browser:browser /home/browser/.vnc/.de-was-selected"},
		// Create a default KasmVNC user "user" with write permission.
		// The actual password is set at handoff time; this just ensures the
		// user entry exists so vncserver doesn't prompt for user creation.
		kasmPasswdCmd(distro),
	)

	// ARM64 (aarch64): build a small LD_PRELOAD shim that masks problematic
	// HWCAP/HWCAP2 CPU feature bits. On Apple Silicon Macs, the Docker Desktop
	// VM advertises advanced ARMv9 features (SVE2, SME, SME2, BF16, etc.) via
	// getauxval(AT_HWCAP/AT_HWCAP2). Libraries like libjpeg-turbo, Skia,
	// BoringSSL, and zlib detect these features at runtime and use optimized
	// code paths — but some of these instructions are not fully functional in
	// the nested virtualization stack (macOS → Docker VM), causing SIGILL
	// (exit 132) in Chromium.
	//
	// The shim intercepts getauxval() and masks out everything beyond baseline
	// ARMv8.0 + safe extensions (NEON, AES, SHA, CRC32, atomics). This forces
	// all libraries to use their baseline NEON code paths which work correctly.
	// It is installed into /etc/ld.so.preload so build and later
	// session processes pick it up without depending on launch scripts.
	//
	// Do not resolve the real getauxval via dlsym(RTLD_NEXT) from inside
	// getauxval: under /etc/ld.so.preload that pointer is often NULL (SIGSEGV)
	// or the shim itself (infinite recursion). Cache /proc/self/auxv instead.
	if arch == "aarch64" {
		cmds = append(cmds,
			// Install gcc to compile the shim, unless it is already there
			// (core tools ship build-essential). The marker records that
			// this step installed it, so only then is it removed again.
			[]string{"sh", "-c", "command -v gcc >/dev/null 2>&1 || { apt-get install -y gcc && touch " + browserTempGCCMarker + "; }"},
			// Write the C source, compile to shared library, clean up
			[]string{"sh", "-c",
				fmt.Sprintf(`cat > /tmp/hwcap_mask.c << 'SHIMEOF'
%s
SHIMEOF
gcc -shared -fPIC -o /usr/lib/hwcap_mask.so /tmp/hwcap_mask.c
rm -f /tmp/hwcap_mask.c
printf '/usr/lib/hwcap_mask.so\n' > /etc/ld.so.preload`, hwcapMaskShimSource),
			},
			// Remove gcc again only when it was installed just for the shim.
			// Removing it unconditionally (with autoremove) also removed
			// build-essential and make from the default @base image.
			[]string{"sh", "-c", "if [ -f " + browserTempGCCMarker + " ]; then apt-get remove -y gcc && apt-get autoremove -y; rm -f " + browserTempGCCMarker + "; fi"},
		)
	}

	// Common: fix ownership of browser home directory.
	// In unprivileged LXC containers on Docker+Incus, the UID shift
	// (ShiftTemplateRootfs) makes files owned by nobody:nogroup after
	// the template is snapshotted. Ensure the browser user owns its
	// home directory and all files within it.
	cmds = append(cmds,
		[]string{"chown", "-R", "browser:browser", "/home/browser"},
	)

	// Common: clean up apt cache to reduce image size
	cmds = append(cmds,
		[]string{"apt-get", "clean"},
		[]string{"rm", "-rf", "/var/lib/apt/lists/*"},
	)

	return cmds
}

// kasmPasswdCmd returns the install step for pre-creating the KasmVNC
// "user" account. On Incus (DistroUbuntuNoble), this uses runuser to
// switch to the browser user so the password file is owned correctly.
// On K8s/fuse-overlayfs (DistroDebianBookworm), execve() as non-root
// returns EOPNOTSUPP on fuse.fuse-overlayfs mounts backed by NFS
// lowerdirs, so we run as root with an explicit output path instead.
func kasmPasswdCmd(distro LinuxDistro) []string {
	switch distro {
	case DistroDebianBookworm:
		// K8s sandbox chroot runs under squash_to_root semantics;
		// everything is UID 0. Run kasmvncpasswd directly as root,
		// specifying the password file path explicitly. We write to
		// BOTH /root/.kasmpasswd (where vncserver looks when running
		// as root at runtime) and /home/browser/.kasmpasswd (fallback
		// for when vncserver is launched with HOME=/home/browser).
		return []string{"sh", "-c",
			`printf "kasmvnc\nkasmvnc\n" | /usr/bin/kasmvncpasswd -u user -w /home/browser/.kasmpasswd && ` +
				`cp /home/browser/.kasmpasswd /root/.kasmpasswd`,
		}
	default: // DistroUbuntuNoble — Incus containers with real UID namespaces
		// Use runuser instead of su — in unprivileged LXC containers on
		// Docker+Incus, su fails with "Authentication failure" because
		// PAM can't read /etc/shadow (UID namespace mapping breaks
		// pam_unix). runuser (part of util-linux) bypasses PAM.
		return []string{"sh", "-c",
			`printf "kasmvnc\nkasmvnc\n" | runuser -u browser -- /usr/bin/kasmvncpasswd -u user -w`,
		}
	}
}

// browserStackHealthyScript returns a shell snippet that exits 0 when Chromium
// and the socat CDP bridge are both listening. Used for
// idempotent StartChromiumInContainer and script-level skip-if-running.
func browserStackHealthyScript() string {
	return fmt.Sprintf(
		`pgrep -u browser -f -- '--remote-debugging-port=' >/dev/null 2>&1 && `+
			`{ ss -tln 2>/dev/null | grep -q ':%d ' || grep -qi ':%04X ' /proc/net/tcp 2>/dev/null; } && `+
			`{ ss -tln 2>/dev/null | grep -q ':%d ' || grep -qi ':%04X ' /proc/net/tcp 2>/dev/null; }`,
		internalCDPPort, internalCDPPort,
		DefaultCDPPort, DefaultCDPPort,
	)
}

// socatBridgeKillPattern is the pkill/pgrep -f pattern for the CDP socat
// bridge. Anchored at ^ so it matches only a real `socat TCP-LISTEN:…`
// argv, never a launcher shell whose cmdline embeds that string in an
// `sh -c` script body.
func socatBridgeKillPattern() string {
	return fmt.Sprintf("^socat TCP-LISTEN:%d,", DefaultCDPPort)
}

// killStaleBrowserStackScript clears half-dead Chromium/socat remnants so a
// relaunch can rebind CDP ports cleanly. Match by --remote-debugging-port=
// (not bare chrome|chromium) and an argv-anchored socat pattern so pkill
// cannot hit a launcher shell whose cmdline embeds those words.
func killStaleBrowserStackScript() string {
	return fmt.Sprintf(
		`pkill -u browser -f -- '--remote-debugging-port=' 2>/dev/null || true
pkill -f -- '%s' 2>/dev/null || true
sleep 0.5
`, socatBridgeKillPattern())
}

// cdpVerifyScript polls until the internal DevTools port is listening, or fails
// with a diagnostic message. engineLabel is used in error text only.
func cdpVerifyScript(engineLabel string) string {
	return fmt.Sprintf(`
CDP_READY=0
for i in 1 2 3 4 5 6 7 8 9 10; do
  if ss -tln 2>/dev/null | grep -q ':%d '; then
    CDP_READY=1
    break
  fi
  sleep 0.5
done
if [ "$CDP_READY" = "0" ]; then
  echo "%s started but DevTools port %d is not listening after 5s." >&2
  echo "Listening ports:" >&2
  ss -tln >&2 2>/dev/null
  if [ -n "$BROWSER_LOG" ] && [ -f "$BROWSER_LOG" ]; then
    echo "--- browser log ---" >&2
    cat "$BROWSER_LOG" >&2 2>/dev/null
    echo "--- end log ---" >&2
  fi
  exit 1
fi
`, internalCDPPort, engineLabel, internalCDPPort)
}

// buildLaunchScript generates the shell script that starts the browser inside
// the container. Extracted from StartChromiumInContainer so it can be tested
// without a live sandbox session.
//
// The script is idempotent: if Chromium + socat are already healthy it exits 0
// without stacking another instance. Half-dead remnants are killed first.
func buildLaunchScript(engine string, cfg BrowserContainerConfig, width, height int) string {
	// socat bridge: expose CDP on all interfaces. Skip if already listening.
	// Use the same argv-anchored pattern as killStale (pgrep is read-only
	// but keep patterns consistent so "already up" detection matches kills).
	socatBridge := fmt.Sprintf(
		"if ! pgrep -f -- '%s' >/dev/null 2>&1; then\n"+
			"  socat TCP-LISTEN:%d,fork,bind=0.0.0.0,reuseaddr TCP:127.0.0.1:%d &\n"+
			"fi\n",
		socatBridgeKillPattern(), DefaultCDPPort, internalCDPPort,
	)

	display := fmt.Sprintf(":%s", kasmVNCDisplay)

	// On Docker+Incus (Apple Silicon Macs), the Docker Desktop VM advertises
	// advanced ARMv9 CPU features (SVE2, SME, SME2, BF16, BTI, etc.) via
	// getauxval(AT_HWCAP/AT_HWCAP2). Libraries bundled in Chromium
	// (libjpeg-turbo, Skia, BoringSSL, zlib) detect these at runtime and use
	// optimized code paths — but some instructions are not fully functional
	// through the nested virtualization stack (macOS → Docker VM → Incus LXC),
	// causing SIGILL crashes on image-heavy pages.
	//
	// The fix is hwcap_mask.so (compiled during template creation for aarch64),
	// which intercepts getauxval() and masks HWCAP/HWCAP2 down to safe ARMv8.0
	// baseline features. This forces all libraries to use their baseline NEON
	// code paths which work correctly.
	ldPreload := ""
	// Apply the optional architecture shim only when provisioned.
	ldPreload = "${LD_PRELOAD:+LD_PRELOAD=$LD_PRELOAD }"

	idempotentPreamble := fmt.Sprintf(`# Idempotent: reuse a healthy browser stack (CDP reconnect path).
if %s; then
  %sexit 0
fi
# Half-dead remnants (proc without port, or port without proc) break relaunch.
%s`, browserStackHealthyScript(), socatBridge, killStaleBrowserStackScript())

	if !IsContainerCompatibleEngine(engine) {
		return "echo 'unsupported browser engine: select default' >&2; exit 1"
	}
	proxyFlag := ""
	if cfg.Proxy != "" {
		proxyFlag = fmt.Sprintf(" --proxy-server=%s", cfg.Proxy)
	}

	return fmt.Sprintf(`set -e
if ! command -v chromium >/dev/null 2>&1; then
  echo "Chromium is not installed; rebuild the base template" >&2
  exit 1
fi
if ! command -v Xkasmvnc >/dev/null 2>&1; then
  echo "KasmVNC is required; rebuild the base template" >&2
  exit 1
fi
export DISPLAY=:0
if ! xdpyinfo -display "$DISPLAY" >/dev/null 2>&1; then
  echo "KasmVNC display is not ready; start KasmVNC before Chromium" >&2
  exit 1
fi
if [ -f /usr/lib/hwcap_mask.so ]; then export LD_PRELOAD=/usr/lib/hwcap_mask.so; fi
%s
export DISPLAY=%s
BROWSER_LOG=/tmp/chromium.log
runuser -l browser -c "%sDISPLAY=%s chromium \
  --no-sandbox \
  --test-type \
  --disable-gpu \
  --disable-dev-shm-usage \
  --remote-debugging-port=%d \
  --window-size=%d,%d \
  --user-data-dir=%s \
  --disable-background-timer-throttling \
  --disable-backgrounding-occluded-windows \
  --disable-renderer-backgrounding \
  --disable-blink-features=AutomationControlled \
  --no-first-run \
  --no-default-browser-check \
  --noerrdialogs \
  --disable-features=TranslateUI%s \
  about:blank >$BROWSER_LOG 2>&1 &"
sleep 2
if ! pgrep -u browser -f 'chrome|chromium' >/dev/null 2>&1; then
  echo "Chromium process died on startup." >&2
  echo "--- browser log ---" >&2
  cat $BROWSER_LOG >&2 2>/dev/null
  echo "--- end log ---" >&2
  exit 1
fi
%s
# Bridge CDP port to all interfaces so the host can connect
%s`, idempotentPreamble, display, ldPreload, display, internalCDPPort, width, height, BrowserProfileMountPath, proxyFlag,
		cdpVerifyScript("Chromium"), socatBridge)
}

// formatBrowserLaunchExitError builds a launch failure error. Exit 143 is
// labeled as SIGTERM. When stdout/stderr is empty, pull browser logs from the
// container so agents see a real diagnostic instead of inventing causes.
func formatBrowserLaunchExitError(exitCode int, output string) error {
	out := strings.TrimSpace(output)
	if exitCode == 143 {
		if out == "" {
			return fmt.Errorf("browser launch exited with code 143 (interrupted by SIGTERM)")
		}
		return fmt.Errorf("browser launch exited with code 143 (interrupted by SIGTERM): %s", out)
	}
	if out == "" {
		return fmt.Errorf("browser launch exited with code %d", exitCode)
	}
	return fmt.Errorf("browser launch exited with code %d: %s", exitCode, out)
}

func isLaunchExit143(err error) bool {
	if err == nil {
		return false
	}
	s := err.Error()
	return strings.Contains(s, "exited with code 143") || strings.Contains(s, "interrupted by SIGTERM")
}
