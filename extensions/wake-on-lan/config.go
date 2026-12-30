package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/netip"
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"
)

// settings are the extension's configuration, the same on the hub and on the computers that send.
type settings struct {
	Machines []string    `json:"machines"`
	Devices  []deviceRow `json:"devices"`
}

type deviceRow struct {
	Name    string `json:"name"`
	MAC     string `json:"mac"`
	Address string `json:"address"`
}

// device is a registered computer whose row passed every check.
type device struct {
	id   wire.CloudInstanceID
	name string
	mac  mac
	addr netip.Addr
}

type mac [6]byte

var (
	errName    = errors.New("no name")
	errMAC     = errors.New("not a computer's MAC address")
	errAddress = errors.New("not a private IPv4 address")
	errTwice   = errors.New("registered twice")
)

// parseMAC reads aa:bb:cc:dd:ee:ff, aa-bb-cc-dd-ee-ff or aabbccddeeff. A group address (broadcast and multicast) and
// the all-zero address name no single computer and are refused.
func parseMAC(s string) (mac, error) {
	var m mac
	s = strings.TrimSpace(s)
	if len(s) == 17 {
		sep := s[2:3]
		if sep != ":" && sep != "-" {
			return mac{}, errMAC
		}
		parts := strings.Split(s, sep)
		if len(parts) != 6 {
			return mac{}, errMAC
		}
		s = strings.Join(parts, "")
	}
	raw, err := hex.DecodeString(s)
	if err != nil || len(raw) != len(m) {
		return mac{}, errMAC
	}
	copy(m[:], raw)
	if m == (mac{}) || m[0]&1 != 0 {
		return mac{}, errMAC
	}
	return m, nil
}

// deviceID names a computer by its MAC address without spelling it: the id is written to the hub's audit. Another MAC
// address is another id, so a link made for one computer never wakes another.
func deviceID(m mac) wire.CloudInstanceID {
	sum := sha256.Sum256(append([]byte("wake-on-lan\x00"), m[:]...))
	return wire.CloudInstanceID("pc-" + hex.EncodeToString(sum[:8]))
}

// row names the row as this program has it. The two programs get new settings at different moments; a computer whose
// row differs from the one the user approved sends nothing.
func (d device) row() string {
	sum := sha256.Sum256([]byte(string(d.id) + "\x00" + d.addr.String()))
	return hex.EncodeToString(sum[:8])
}

func parseDevice(r deviceRow) (device, error) {
	name := strings.Join(strings.Fields(r.Name), " ")
	if name == "" {
		return device{}, errName
	}
	m, err := parseMAC(r.MAC)
	if err != nil {
		return device{}, err
	}
	addr, err := netip.ParseAddr(strings.TrimSpace(r.Address))
	if err != nil || !addr.Is4() || !addr.IsPrivate() {
		return device{}, errAddress
	}
	return device{id: deviceID(m), name: name, mac: m, addr: addr}, nil
}

// devicesOf are the rows that pass every check, in their order, and the first problem with the index of its row (-1
// when there is none). A bad row is left out, never guessed at.
func devicesOf(rows []deviceRow) (list []device, bad int, problem error) {
	bad = -1
	seen := map[wire.CloudInstanceID]bool{}
	for i, r := range rows {
		d, err := parseDevice(r)
		if err == nil && seen[d.id] {
			err = errTwice
		}
		if err != nil {
			if bad < 0 {
				bad, problem = i, err
			}
			continue
		}
		seen[d.id] = true
		list = append(list, d)
	}
	return list, bad, problem
}

func findDevice(list []device, id wire.CloudInstanceID) (device, bool) {
	for _, d := range list {
		if d.id == id {
			return d, true
		}
	}
	return device{}, false
}
