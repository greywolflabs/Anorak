// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package sandbox

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"

	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/json"
)

// bridgeSocket is the listener's socket in its folder, which both ends reach from inside the folder, so the
// sandbox's path never makes it too long for a socket.
const bridgeSocket = "s"

var _ runner.BridgeWorkspace = (*workspace)(nil)

// StartBridge starts the turn's tools bridge listener as the person, in a new folder of the sandbox's only their
// account can open, for the agent's processes only, and answers the stub the agent starts to reach it.
func (w *workspace) StartBridge(ctx context.Context, stderr io.Writer, token string, agent *runner.Process) (*runner.Process, *runner.MCPStdio, error) {
	if agent == nil || agent.PID <= 0 {
		return nil, nil, errors.New("the tools bridge needs the agent's process")
	}
	header, err := json.Marshal(&runner.BridgeStart{Token: token})
	if err != nil {
		return nil, nil, err
	}
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return nil, nil, err
	}
	id := hex.EncodeToString(raw)
	cmd := w.u.command(ctx, w.osUser, w.person, "bridge", "--exec", id, "--runner-pid", strconv.Itoa(os.Getpid()), "--within", strconv.Itoa(agent.PID))
	cmd.Stderr = stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	stop := func() error {
		err := cmd.Cancel()
		if errors.Is(err, os.ErrProcessDone) {
			return nil
		}
		return err
	}
	if _, err := stdin.Write(append(header, '\n')); err != nil {
		_ = stop()
		_ = cmd.Wait()
		return nil, nil, err
	}
	command, args, env := w.u.stub("bridge-dial", "--config", w.u.configPath, "--user", strconv.FormatInt(w.person, 10), "--exec", id)
	return runner.NewProcess(stdin, stdout, cmd.Wait, stop), &runner.MCPStdio{Command: command, Args: args, Env: env}, nil
}

// bridgeDial is the stub the agent starts as an MCP server: it connects to the listener of the bridge id with the
// token in runner.BridgeTokenEnv and relays its standard input and output.
func (l layout) bridgeDial(id string, stdin io.Reader, stdout io.Writer) error {
	if !execIDRe.MatchString(id) {
		return errors.New("bridge-dial needs an ID")
	}
	token := os.Getenv(runner.BridgeTokenEnv)
	if token == "" {
		return errors.New("bridge-dial needs the turn's token in " + runner.BridgeTokenEnv)
	}
	if err := os.Chdir(l.mcpDir(id)); err != nil {
		return fmt.Errorf("the tools bridge isn't running: %w", err)
	}
	c, err := net.Dial("unix", bridgeSocket)
	if err != nil {
		return fmt.Errorf("the tools bridge isn't running: %w", err)
	}
	return runner.DialBridge(c, token, stdin, stdout)
}
