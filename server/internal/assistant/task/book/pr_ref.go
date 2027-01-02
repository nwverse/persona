package book

import (
	"strconv"
	"strings"
)

func ParsePRRef(targetRef string) (repo string, number int, ok bool) {
	if m := CiPRURL.FindStringSubmatch(targetRef); m != nil {
		n, err := strconv.Atoi(m[2])
		if err == nil && n > 0 {
			return m[1], n, true
		}
		return "", 0, false
	}
	if !strings.Contains(targetRef, "://") {
		if repoPart, numPart, found := strings.Cut(targetRef, "#"); found {
			parts := strings.Split(repoPart, "/")
			if len(parts) == 2 && parts[0] != "" && parts[1] != "" {
				if n, err := strconv.Atoi(numPart); err == nil && n > 0 {
					return repoPart, n, true
				}
			}
		}
	}
	return "", 0, false
}
