package agyresume

import (
	"errors"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/rpc"
)

// ErrorCode extracts the stable RPC error code from a node/runtime error. It
// mirrors node.rpcCode without importing the node root package (which would be
// an import cycle).
func ErrorCode(err error) string {
	if err == nil {
		return ""
	}
	var re *rpc.Error
	if errors.As(err, &re) {
		return re.Code
	}
	return ""
}

func itoa(v int) string { return strconv.Itoa(v) }

func hasPrefix(s, prefix string) bool { return strings.HasPrefix(s, prefix) }
