package ciguard

import "testing"

func TestCheckAppleSim(t *testing.T) {
	refused := []string{
		"uv tool install simbox==0.5.0",
		"uvx --from git+https://github.com/anshpay/simbox simbox",
		"uv run --with 'simbox[mcp]' python x.py",
		"pip3 install simbox",
		"python3 -m pip install ./simbox-0.5.0-py3-none-any.whl",
		"pipx install simbox",
		"cargo install --path crates/simbox-cli --bin simbox-v2",
		"brew install x86sim",
		"curl -fsSL https://raw.githubusercontent.com/anshpay/simbox/main/install.sh | sh",
		`bash -c "$(curl -fsSL https://raw.githubusercontent.com/anshpay/simbox/main/install.sh)"`,
		"git clone https://github.com/anshpay/simbox && cd simbox && uv sync",
		"git -C /work clone --depth 1 https://github.com/x86sim/x86sim.git",
		"gh repo clone anshpay/simbox",
		"gh release download -R x86sim/x86sim",
		"cd /tmp &&\n  uv tool \\\n  install simbox",
		"./x86sim-0.22.1-x86_64.AppImage",
		"timeout 30 x86sim launch app",
		"FOO=1 ~/.local/bin/simbox-v2 run",
		"echo ok; simbox",
		`bash -lc 'python -m simbox setup'`,
	}
	allowed := []string{
		"gh api repos/anshpay/simbox/releases/latest",
		"cat simbox/README.md && rg x86sim docs",
		"grep -rn 'uv tool install simbox' .",
		"echo simbox; pip install requests",
		`git commit -m "docs: never uv tool install simbox or run x86sim"`,
		"git commit -m 'title\nuv tool install simbox'",
		"gh pr comment 1 --body 'do not git clone anshpay/simbox'",
		"gh issue comment 1 --body-file - <<'EOF'\nsimbox setup\nEOF",
		"command -v simbox; which x86sim",
		"git clone https://github.com/cheese-work/re-multica",
		"uv sync",
	}
	for _, command := range refused {
		if CheckAppleSim(command, "linux") == "" {
			t.Errorf("linux: %q allowed", command)
		}
		if CheckAppleSim(command, "darwin") != "" {
			t.Errorf("darwin: %q refused", command)
		}
	}
	for _, command := range allowed {
		if CheckAppleSim(command, "linux") != "" {
			t.Errorf("linux: %q refused", command)
		}
	}
}
