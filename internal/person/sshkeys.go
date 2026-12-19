// SPDX-License-Identifier: AGPL-3.0-or-later

package person

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"strings"

	"golang.org/x/crypto/ssh"
)

// NormalizeSSHHost is NormalizeHost for a host signed in to over SSH, whose
// usual port is 22.
func NormalizeSSHHost(raw string) (string, error) {
	h := strings.TrimSpace(raw)
	if _, _, err := net.SplitHostPort(h); err != nil && h != "" {
		h = net.JoinHostPort(strings.Trim(h, "[]"), "22")
	}
	return NormalizeHost(h)
}

// sshUser is what the name of a user at a host is written in. It goes on a
// line of ssh's configuration, so nothing that could end the line or the
// word is let through.
func sshUser(name string) bool {
	return name != "" && len(name) <= 64 && !strings.HasPrefix(name, "-") &&
		strings.TrimLeft(strings.ToLower(name), "abcdefghijklmnopqrstuvwxyz0123456789._-") == ""
}

// checkSSH reads the draft of an SSH key. The key itself is not part of
// it: the box makes one when the draft is approved.
func (d SecretDraft) checkSSH() (SecretDraft, error) {
	if d.Value != "" {
		return d, errors.New("the box makes an SSH key itself, so none is given to it")
	}
	if d.Scheme != "" {
		return d, errors.New("an SSH key is used in one way")
	}
	host, err := NormalizeSSHHost(d.Host)
	if err != nil {
		return d, err
	}
	d.Host = host
	if !sshUser(d.Who) {
		return d, errors.New("name the user to sign in as, in letters, digits, dots and dashes: git, at most places that keep code")
	}
	key, err := readSSHKey(d.HostKey)
	if err != nil {
		return d, errors.New("an SSH key needs the key its host proves itself with")
	}
	// Written out again, so that a comment in it is not kept.
	d.HostKey = sshLine(key, "")
	return d, nil
}

func readSSHKey(line string) (ssh.PublicKey, error) {
	key, _, _, rest, err := ssh.ParseAuthorizedKey([]byte(line))
	if err != nil {
		return nil, err
	}
	if len(rest) != 0 {
		return nil, errors.New("more than one key")
	}
	return key, nil
}

func sshLine(key ssh.PublicKey, comment string) string {
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
	if comment != "" {
		line += " " + comment
	}
	return line
}

// makeSSHKey makes a key: what is sealed, and the public half with a
// comment that says what it is where it is listed at the host.
func makeSSHKey(name string) (private, public string, err error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", "", err
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		return "", "", err
	}
	half, err := ssh.NewPublicKey(pub)
	if err != nil {
		return "", "", err
	}
	return string(pem.EncodeToMemory(block)), sshLine(half, "fintan-"+name), nil
}

// SSHKeys is an SSH key's public half and the key of its host.
func (x Secret) SSHKeys() (public, host ssh.PublicKey, err error) {
	if public, err = readSSHKey(x.Public); err != nil {
		return nil, nil, fmt.Errorf("read the SSH key %s: %w", x.Name, err)
	}
	if host, err = readSSHKey(x.HostKey); err != nil {
		return nil, nil, fmt.Errorf("read the host's key for %s: %w", x.Name, err)
	}
	return public, host, nil
}

// Signer opens an SSH key.
func (v SecretValue) Signer() (ssh.Signer, error) {
	s, err := ssh.ParsePrivateKey([]byte(v.Value))
	if err != nil {
		// The library's error is not passed on: it was reading a key.
		return nil, errors.New("the SSH key cannot be read")
	}
	return s, nil
}

// Fingerprint is how ssh and the places that publish their keys write one.
func Fingerprint(line string) string {
	key, err := readSSHKey(line)
	if err != nil {
		return ""
	}
	return ssh.FingerprintSHA256(key)
}

// Address is where a secret signs in, as a person reads it: a host, and
// for an SSH key the user as well. It is empty for a variable.
func (x Secret) Address() string {
	switch x.Kind {
	case KindLogin:
		return ShowHost(x.Host)
	case KindSSH:
		return x.Who + "@" + strings.TrimSuffix(x.Host, ":22")
	}
	return ""
}
