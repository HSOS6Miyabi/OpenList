package mount

import (
	"strconv"
	"strings"
	"time"
)

// fallbackLeaseRecordOwned reports whether a fallback lease record belongs to
// the given instance and per-acquisition lease ID. Older 3-field records
// (pid token timestamp) only carry the instance token.
func fallbackLeaseRecordOwned(fields []string, instanceToken, id string) bool {
	if len(fields) >= 4 {
		return fields[1] == instanceToken && fields[2] == id
	}
	if len(fields) == 3 {
		return fields[1] == instanceToken
	}
	if len(fields) == 2 {
		return fields[1] == instanceToken
	}
	return false
}

// fallbackLeaseRecordTimestamp extracts the payload timestamp from either the
// current 4-field layout (pid token leaseID timestamp) or the older 3-field
// tokenized layout (pid token timestamp).
func fallbackLeaseRecordTimestamp(fields []string) (int64, bool) {
	field := ""
	if len(fields) >= 4 {
		field = fields[3]
	} else if len(fields) == 3 {
		field = fields[2]
	}
	if field == "" {
		return 0, false
	}
	ns, err := strconv.ParseInt(field, 10, 64)
	if err != nil {
		return 0, false
	}
	return ns, true
}

// fallbackLeaseAge returns the younger of the file mtime and payload
// timestamp ages, clamping implausible future timestamps to a bounded stale
// age so backward/forward clock jumps neither pin stale leases forever nor
// make a live lease immediately reclaimable.
func fallbackLeaseAge(now, mtime time.Time, fields []string) time.Duration {
	const maxFuture = 5*time.Minute + time.Nanosecond
	bounded := func(t time.Time) time.Duration {
		age := now.Sub(t)
		if age >= 0 {
			return age
		}
		if t.After(now.Add(maxFuture)) {
			return maxFuture
		}
		return 0
	}
	age := bounded(mtime)
	if ns, ok := fallbackLeaseRecordTimestamp(fields); ok {
		if payloadAge := bounded(time.Unix(0, ns)); payloadAge < age {
			age = payloadAge
		}
	}
	return age
}

func fallbackLeaseFields(record string) []string {
	return strings.Fields(record)
}
