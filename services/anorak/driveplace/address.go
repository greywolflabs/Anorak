// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package driveplace

import (
	"net"
	"net/netip"
	"strconv"
	"strings"
)

const smbPort = 445

// SMBAddress is a Samba share: its server, port and share name, and the folder in it the Drive uses.
type SMBAddress struct {
	Host   string // lower case; an IPv6 address without brackets
	Port   int
	Share  string
	Folder string // slash-separated, "" for the whole share
}

// String is the normalized address without the folder, as smb://host[:port]/share.
func (a SMBAddress) String() string {
	host := a.Host
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if a.Port != smbPort {
		host += ":" + strconv.Itoa(a.Port)
	}
	return "smb://" + host + "/" + a.Share
}

// WithFolder is the address and its folder, as people read it.
func (a SMBAddress) WithFolder() string {
	if a.Folder == "" {
		return a.String()
	}
	return a.String() + "/" + a.Folder
}

// DialAddr is the server's host:port.
func (a SMBAddress) DialAddr() string { return net.JoinHostPort(a.Host, strconv.Itoa(a.Port)) }

// ParseSMBAddress reads smb://host[:port]/share[/folder], \\host\share[\folder] or //host/share[/folder], with the
// optional folder joined to the address's own.
func ParseSMBAddress(address, folder string) (SMBAddress, error) {
	s := strings.ReplaceAll(strings.TrimSpace(address), `\`, "/")
	if len(s) >= 4 && strings.EqualFold(s[:4], "smb:") {
		s = s[4:]
	}
	rest, ok := strings.CutPrefix(s, "//")
	if !ok {
		return SMBAddress{}, inputError("Write the share as smb://host/share or \\\\host\\share.")
	}
	hostPort, sharePath, _ := strings.Cut(rest, "/")
	if strings.Contains(hostPort, "@") {
		return SMBAddress{}, inputError("Put the user name in its own field, not in the address.")
	}
	a := SMBAddress{Port: smbPort}
	host, err := parseHostPort(hostPort, &a.Port)
	if err != nil {
		return SMBAddress{}, err
	}
	a.Host = host
	segments, err := folderSegments(sharePath)
	if err != nil {
		return SMBAddress{}, err
	}
	if len(segments) == 0 {
		return SMBAddress{}, inputError("The address needs the share's name, as smb://host/share.")
	}
	a.Share = segments[0]
	more, err := folderSegments(strings.ReplaceAll(folder, `\`, "/"))
	if err != nil {
		return SMBAddress{}, err
	}
	a.Folder = strings.Join(append(segments[1:], more...), "/")
	return a, nil
}

func parseHostPort(hostPort string, port *int) (string, error) {
	host := hostPort
	if strings.HasPrefix(hostPort, "[") || strings.Count(hostPort, ":") == 1 {
		h, p, err := net.SplitHostPort(hostPort)
		if err != nil && strings.HasPrefix(hostPort, "[") && strings.HasSuffix(hostPort, "]") {
			h, p, err = hostPort[1:len(hostPort)-1], "", nil
		}
		if err != nil {
			return "", inputError("The share's server isn't a usable host name or address.")
		}
		if p != "" {
			n, err := strconv.Atoi(p)
			if err != nil || n < 1 || n > 65535 {
				return "", inputError("The port must be a number from 1 to 65535.")
			}
			*port = n
		}
		host = h
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.Unmap().String(), nil
	}
	if host == "" || len(host) > 253 || strings.Trim(host, "abcdefghijklmnopqrstuvwxyz0123456789.-_") != "" {
		return "", inputError("The share's server isn't a usable host name or address.")
	}
	return host, nil
}

// folderSegments splits a slash-separated folder, dropping empty and "." segments and refusing "..".
func folderSegments(p string) ([]string, error) {
	var out []string
	for seg := range strings.SplitSeq(p, "/") {
		switch {
		case seg == "" || seg == ".":
		case seg == "..":
			return nil, inputError(`A folder can't contain "..".`)
		case strings.ContainsAny(seg, "\x00:*?\"<>|"):
			return nil, inputError("The folder " + seg + " has a character a share can't hold.")
		default:
			out = append(out, seg)
		}
	}
	return out, nil
}
