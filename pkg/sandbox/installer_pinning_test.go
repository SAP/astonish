package sandbox

import (
	"regexp"
	"strings"
	"testing"
)

var sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)

func installScripts(cmds [][]string) []string {
	out := make([]string, 0, len(cmds))
	for _, c := range cmds {
		out = append(out, strings.Join(c, " "))
	}
	return out
}

func allPinnedInstallCommands() map[string][]string {
	m := map[string][]string{"core": installScripts(CoreToolInstallCommands())}
	for _, distro := range []LinuxDistro{DistroDebianBookworm, DistroUbuntuNoble} {
		for _, arch := range []string{"x86_64", "aarch64"} {
			m["browser/"+string(distro)+"/"+arch] = installScripts(BrowserContainerInstallCommands("default", arch, distro))
		}
	}
	return m
}

// No installer may be piped into a shell: every third-party download is a
// pinned artifact verified with sha256sum before use.
func TestInstallCommandsHaveNoPipeToShell(t *testing.T) {
	pipe := regexp.MustCompile(`\|\s*(sudo\s+)?(ba|z|da)?sh\b`)
	for name, steps := range allPinnedInstallCommands() {
		for _, s := range steps {
			if pipe.MatchString(s) {
				t.Errorf("%s: pipe-to-shell installer: %s", name, s)
			}
		}
	}
}

// Every curl/wget download must be followed (in the same or a later step)
// by a sha256sum -c check before anything else runs it.
func TestInstallDownloadsAreChecksummed(t *testing.T) {
	dl := regexp.MustCompile(`\b(curl|wget)\b`)
	for name, steps := range allPinnedInstallCommands() {
		for i, s := range steps {
			if !dl.MatchString(s) {
				continue
			}
			verified := strings.Contains(s, "sha256sum -c -")
			if !verified && i+1 < len(steps) {
				verified = strings.Contains(steps[i+1], "sha256sum -c -")
			}
			// The apt-get install lists name curl/wget as packages, not downloads.
			if strings.HasPrefix(s, "apt-get install") {
				continue
			}
			if !verified {
				t.Errorf("%s: download without sha256 verification: %s", name, s)
			}
		}
	}
}

func TestPinnedChecksumsAreSHA256(t *testing.T) {
	check := func(label, sum string) {
		if !sha256Hex.MatchString(sum) {
			t.Errorf("%s: %q is not a 64-char lowercase hex sha256", label, sum)
		}
	}
	check("nodesource key", nodeSourceKeySHA256)
	for _, a := range []string{"x86_64", "aarch64"} {
		sum, ok := uvSHA256[a]
		if !ok {
			t.Errorf("uv: missing checksum for %s", a)
		}
		check("uv "+a, sum)
	}
	for _, distro := range []LinuxDistro{DistroDebianBookworm, DistroUbuntuNoble} {
		for _, debArch := range []string{"amd64", "arm64"} {
			name := kasmVNCDebName(depsFor(distro).kasmVNCSuffix, debArch)
			sum, ok := kasmVNCSHA256[name]
			if !ok {
				t.Errorf("kasmvnc: missing checksum for rendered %s", name)
			}
			check(name, sum)
		}
	}
}

func TestUVInstallPinned(t *testing.T) {
	s := uvInstallCommand()
	for _, want := range []string{
		"https://github.com/astral-sh/uv/releases/download/" + uvVersion + "/",
		uvSHA256["x86_64"], uvSHA256["aarch64"],
		`case "$(uname -m)" in`, "sha256sum -c -", "/usr/local/bin/", "ln -sf /usr/local/bin/uvx /root/.local/bin/uvx", "set -e",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("uv install missing %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "astral.sh/uv/install.sh") {
		t.Error("uv install must not use the unpinned installer script")
	}
}

func TestNodeSourceRepoPinned(t *testing.T) {
	s := nodeSourceRepoCommand()
	for _, want := range []string{
		"curl -fsSL -o /tmp/nodesource-repo.gpg.key " + nodeSourceKeyURL,
		"echo '" + nodeSourceKeySHA256 + "  /tmp/nodesource-repo.gpg.key' | sha256sum -c -",
		"--dearmor -o /etc/apt/keyrings/nodesource.gpg",
		"deb [signed-by=/etc/apt/keyrings/nodesource.gpg] https://deb.nodesource.com/node_22.x nodistro main",
		"/etc/apt/sources.list.d/nodesource.list", "mkdir -p /etc/apt/keyrings", "apt-get update", "set -e",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("nodesource setup missing %q:\n%s", want, s)
		}
	}
	core := strings.Join(installScripts(CoreToolInstallCommands()), "\n")
	if strings.Index(core, "gnupg") > strings.Index(core, "--dearmor") {
		t.Error("gnupg must be installed before the NodeSource key is dearmored")
	}
}

func TestKasmVNCVerifiedBeforeInstall(t *testing.T) {
	for name, steps := range allPinnedInstallCommands() {
		if name == "core" {
			continue
		}
		dl, verify, install := -1, -1, -1
		for i, s := range steps {
			switch {
			case strings.Contains(s, "-O /tmp/kasmvnc.deb"):
				dl = i
			case strings.Contains(s, "/tmp/kasmvnc.deb' | sha256sum -c -"):
				verify = i
			case s == "apt-get install -y /tmp/kasmvnc.deb":
				install = i
			}
		}
		if dl < 0 || verify != dl+1 || install != verify+1 {
			t.Errorf("%s: want download, verify, install in order; got %d %d %d", name, dl, verify, install)
		}
	}
}

// A distro/arch without a pinned checksum must fail the build, not skip
// verification.
func TestKasmVNCUnknownVariantFailsLoudly(t *testing.T) {
	saved := kasmVNCSHA256
	kasmVNCSHA256 = map[string]string{}
	defer func() { kasmVNCSHA256 = saved }()
	joined := strings.Join(installScripts(BrowserContainerInstallCommands("default", "aarch64", DistroDebianBookworm)), "\n")
	if !strings.Contains(joined, "refusing to install unverified KasmVNC") || !strings.Contains(joined, "exit 1") {
		t.Fatalf("unknown KasmVNC variant must fail loudly:\n%s", joined)
	}
}
