//go:build !unix

package rulebooks

import "os"

const mainRulesReadFlags = os.O_RDONLY
