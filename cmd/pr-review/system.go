package main

import (
	"os"
	"runtime"
	"strconv"
	"strings"
)

// systemOS and osReleaseFile are replaced by tests.
var systemOS, osReleaseFile = runtime.GOOS, "/etc/os-release"

// system is the operating system a fix is for.
type system struct {
	os     string // runtime.GOOS
	distro string // the ID of os-release: "ubuntu", "debian"
	major  int    // the first number of its version
}

func thisSystem() system {
	s := system{os: systemOS}
	if s.os != "linux" {
		return s
	}
	b, _ := os.ReadFile(osReleaseFile) // without it: a Linux not known
	for _, l := range strings.Split(string(b), "\n") {
		k, v, _ := strings.Cut(strings.TrimSpace(l), "=")
		v = strings.Trim(v, `"'`)
		switch k {
		case "ID":
			s.distro = v
		case "VERSION_ID":
			v, _, _ = strings.Cut(v, ".")
			s.major, _ = strconv.Atoi(v)
		}
	}
	return s
}

// fix is what to type, or where to read on, to get n; nil when there is
// nothing to say beyond the gap's own hint. macOS gets Homebrew commands,
// Debian and Ubuntu get apt commands, and any other system a link. claude is
// the command that runs Claude Code.
func (s system) fix(n need, claude string) []string {
	switch n {
	case needClaudeLogin:
		return []string{claude + " auth login"}
	case needGHLogin:
		return []string{"gh auth login"}
	}
	switch {
	case s.os == "darwin":
		switch n {
		case needGit:
			return []string{"brew install git"}
		case needClaude:
			return []string{"brew install --cask claude-code", "claude auth login"}
		case needClaudeUpdate:
			return []string{claude + " update"}
		case needGH:
			return []string{"brew install gh", "gh auth login"}
		case needGHUpdate:
			return []string{"brew upgrade gh"}
		}
	case s.distro == "ubuntu" || s.distro == "debian":
		switch n {
		case needGit:
			if s.distro == "debian" { // the PPA holds builds for Ubuntu only
				return []string{"sudo apt update", "sudo apt install git",
					"if that git is older than 2.45, see https://git-scm.com/downloads/linux"}
			}
			return []string{"sudo add-apt-repository ppa:git-core/ppa", "sudo apt update", "sudo apt install git"}
		case needClaude:
			return []string{"curl -fsSL https://claude.ai/install.sh | bash", "claude auth login"}
		case needClaudeUpdate:
			return []string{claude + " update"}
		case needGH:
			return append(s.aptGH(), "gh auth login")
		case needGHUpdate:
			return ghRepository
		}
	default:
		switch n {
		case needGit:
			return []string{"see https://git-scm.com/downloads/linux"}
		case needClaude:
			return []string{"see https://code.claude.com/docs/en/setup", "claude auth login"}
		case needClaudeUpdate:
			return []string{"see https://code.claude.com/docs/en/setup"}
		case needGH:
			return []string{"see https://github.com/cli/cli#installation", "gh auth login"}
		case needGHUpdate:
			return []string{"see https://github.com/cli/cli#installation"}
		}
	}
	return nil
}

// aptGH installs gh from the distribution, when its gh has gh auth token.
func (s system) aptGH() []string {
	if (s.distro == "ubuntu" && s.major >= 24) || (s.distro == "debian" && s.major >= 12) {
		return []string{"sudo apt update", "sudo apt install gh"}
	}
	return ghRepository
}

// ghRepository installs or updates gh from GitHub's own apt repository.
var ghRepository = []string{
	"sudo mkdir -p -m 755 /etc/apt/keyrings",
	"curl -fsSL https://cli.github.com/packages/githubcli-archive-keyring.gpg | sudo tee /etc/apt/keyrings/githubcli-archive-keyring.gpg > /dev/null",
	"sudo chmod go+r /etc/apt/keyrings/githubcli-archive-keyring.gpg",
	`echo "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/githubcli-archive-keyring.gpg] https://cli.github.com/packages stable main" | sudo tee /etc/apt/sources.list.d/github-cli.list > /dev/null`,
	"sudo apt update",
	"sudo apt install gh",
}
