package updates

// Newer picks the newest tags after current in the same scheme: same v
// prefix, same suffix, same number of parts, no pre-release. latest is the
// newest with the same major; major is the newest with a higher major. Both are
// "" when there is none.
func Newer(current string, tags []string) (latest, major string) {
	cur, ok := parseVersion(current)
	if !ok {
		return "", ""
	}
	var bestSame, bestMajor version
	var sameTag, majorTag string
	for _, t := range tags {
		v, ok := parseVersion(t)
		if !ok || v.pre || v.prefix != cur.prefix || v.suffix != cur.suffix || len(v.nums) != len(cur.nums) {
			continue
		}
		if compare(v.nums, cur.nums) <= 0 {
			continue
		}
		if v.nums[0] == cur.nums[0] {
			if sameTag == "" || compare(v.nums, bestSame.nums) > 0 {
				bestSame, sameTag = v, t
			}
			continue
		}
		if majorTag == "" || compare(v.nums, bestMajor.nums) > 0 {
			bestMajor, majorTag = v, t
		}
	}
	return sameTag, majorTag
}

// compare orders two equal-length part lists: -1, 0 or 1.
func compare(a, b []int) int {
	for i := range a {
		switch {
		case a[i] < b[i]:
			return -1
		case a[i] > b[i]:
			return 1
		}
	}
	return 0
}
