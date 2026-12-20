package schemaselector

import "strings"

// Parts returns the selectors values name as Ptah reads them: each value split
// on commas, each part trimmed of white space, an empty part left out, and each
// part once, in the order it first appears. Ptah lists a selector that matched
// nothing as one such part, so "legacy,archive" is the two selectors "legacy"
// and "archive". The runner and the manager hold a list Ptah wrote to these
// parts, and only this function splits a value, so the two cannot read one
// value differently.
func Parts(values []string) []string {
	var parts []string
	seen := make(map[string]struct{})
	for _, value := range values {
		for part := range strings.SplitSeq(value, ",") {
			part = strings.TrimSpace(part)
			if _, repeated := seen[part]; part == "" || repeated {
				continue
			}
			seen[part] = struct{}{}
			parts = append(parts, part)
		}
	}
	return parts
}
