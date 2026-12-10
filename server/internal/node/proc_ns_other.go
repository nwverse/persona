//go:build !linux

package node

import "github.com/nwverse/persona/server/internal/herdr"

func procInnerNSPID(int) int { return 0 }

func procPIDNSOf(int) string { return "" }

func foreignPIDNS(int) string { return "" }

func translateNSPID(nsPID int, _ string) int { return nsPID }

func findHostPIDsByNSPID(int, string) []int { return nil }

func translatePeerPID(_ int, reportedPID int, reportedStart string) (int, string) {
	return reportedPID, reportedStart
}

func translateHerdrPIDs(_ *herdr.Client, pids []int) []int { return pids }

func translateHerdrPID(_ *herdr.Client, pid int) int { return pid }
