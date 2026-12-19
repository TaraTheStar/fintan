// SPDX-License-Identifier: AGPL-3.0-or-later

package cell

import (
	"context"
	"fmt"
	"net"
	"slices"
	"strings"

	"golang.org/x/crypto/ssh"
)

// AgentPath is where a container finds the SSH agent that signs for it.
const AgentPath = "/run/fintan"

// agentSocket is the agent itself, in that directory.
const agentSocket = AgentPath + "/agent"

// The files that tell ssh how to use a key it does not hold. The first is
// in the directory the system's own configuration reads, so that ssh, and
// git and whatever else runs ssh, needs nothing said on its command line.
const (
	sshConfigPath  = "/etc/ssh/ssh_config.d/fintan.conf"
	sshHostsPath   = "/etc/ssh/fintan_known_hosts"
	sshConnectPath = "/usr/local/libexec/fintan-connect"
)

// sshConnect carries ssh through the proxy, which is the container's only
// way out. It is written for a bare shell and nc, so that nothing but ssh
// itself has to be installed. The answer is read a line at a time up to the
// empty line that ends it; what follows is the host's.
const sshConnect = `#!/bin/sh
p=${https_proxy#http://}
p=${p%/}
{ printf 'CONNECT %s:%s HTTP/1.1\r\nHost: %s:%s\r\n\r\n' "$1" "$2" "$1" "$2"; cat; } | nc "${p%:*}" "${p##*:}" | {
  IFS= read -r status
  case $status in
  *" 200 "*) ;;
  *) echo "the network proxy refused $1 port $2: $status" >&2; exit 1 ;;
  esac
  while IFS= read -r line; do
    [ "$line" = "$(printf '\r')" ] && break
  done
  exec cat
}
`

// SSHConfig is the configuration for a set of keys, and the host keys it
// accepts. A host is accepted with the one key its person approved and no
// other, so nothing can answer in its place.
//
// Every value in it was checked when the key was kept: a host is letters,
// digits and dots, and a user has no space or quote to end its line with.
func SSHConfig(keys []SSHKey) (config, hosts string) {
	keys = slices.Clone(keys)
	slices.SortFunc(keys, func(a, b SSHKey) int { return strings.Compare(a.Host, b.Host) })
	var c, h strings.Builder
	for _, k := range keys {
		host, port, err := net.SplitHostPort(k.Host)
		if err != nil {
			continue
		}
		fmt.Fprintf(&c, "Host %s\n  Port %s\n  User %s\n  IdentityAgent %s\n  IdentityFile none\n  ForwardAgent no\n"+
			"  GlobalKnownHostsFile %s\n  UserKnownHostsFile none\n  StrictHostKeyChecking yes\n  ProxyCommand %s %%h %%p\n",
			host, port, k.User, agentSocket, sshHostsPath, sshConnectPath)
		at := host
		if port != "22" {
			at = "[" + host + "]:" + port
		}
		fmt.Fprintf(&h, "%s %s", at, ssh.MarshalAuthorizedKey(k.HostKey))
	}
	return c.String(), h.String()
}

// configureSSH writes the configuration for a container's keys when they
// differ from what is there. A container that never had one is given no
// files at all.
func (m *Manager) configureSSH(ctx context.Context, name string, s *state, keys []SSHKey) error {
	config, hosts := SSHConfig(keys)
	s.mu.Lock()
	done := s.configured == config+hosts
	s.mu.Unlock()
	if done {
		return nil
	}
	for _, f := range []struct{ path, text string }{
		{sshConnectPath, sshConnect}, {sshHostsPath, hosts}, {sshConfigPath, config},
	} {
		if err := m.Runner.Put(ctx, name, f.path, strings.NewReader(f.text)); err != nil {
			return fmt.Errorf("set the container up for its SSH key: %w", err)
		}
	}
	res, err := m.Runner.Exec(ctx, name, nil, nil, "chmod 755 "+sshConnectPath)
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("set the container up for its SSH key: %s", strings.TrimSpace(res.Output))
	}
	s.mu.Lock()
	s.configured = config + hosts
	s.mu.Unlock()
	return nil
}

// SetupPath reports whether a path is one of the files the Manager writes
// in a container to set it up, beside the files people are shown.
func SetupPath(path string) bool {
	return path == AuthorityPath || path == sshConfigPath || path == sshHostsPath || path == sshConnectPath
}
