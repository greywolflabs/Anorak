// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runnerfleet

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestMissingCommands(t *testing.T) {
	log := `+ make build
/var/run/act/workflow/0: line 2: make: command not found
bash: jq: command not found
sh: 1: protoc: not found
sh: zip: not found
/__w/_temp/a1b2.sh: 3: unzip: not found
zsh: command not found: rg
env: 'node': No such file or directory
Error: exec: "docker": executable file not found in $PATH
make: command not found
curl: (22) The requested URL returned error: 404 Not Found
Error: 404: not found
echo "bash: gcc: command not found"
bash: ./build.sh: command not found`
	assert.Equal(t, []string{"make", "jq", "protoc", "zip", "unzip"}, MissingCommands(log), "each once, at most five")
	assert.Equal(t, []string{"rg", "node", "docker"}, MissingCommands(`zsh: command not found: rg
env: 'node': No such file or directory
Error: exec: "docker": executable file not found in $PATH
Error: 404: not found
echo "bash: gcc: command not found"
bash: ./build.sh: command not found`), "no 404 line, quoted example or path")
	assert.Equal(t, []string{"cargo", "nmake"}, MissingCommands("cargo : The term 'cargo' is not recognized as a name of a cmdlet, function, script file, or executable program.\r\n'nmake' is not recognized as an internal or external command,\r\n"))
	assert.Empty(t, MissingCommands(""))
}
