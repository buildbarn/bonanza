package wellknown

import "time"

// NewTimestampBuilderFromTime builds the Protobuf representation of t.
func NewTimestampBuilderFromTime(t time.Time) *TimestampBuilder {
	return (&TimestampBuilder{}).SetSeconds(t.Unix()).SetNanos(int32(t.Nanosecond()))
}

// Time returns the timestamp if it is present and within the range
// supported by google.protobuf.Timestamp.
func (v TimestampView) Time() (time.Time, bool) {
	seconds, nanos := v.GetSeconds(), v.GetNanos()
	if !v.IsSet() || seconds < -62135596800 || seconds > 253402300799 || nanos < 0 || nanos >= 1e9 {
		return time.Time{}, false
	}
	return time.Unix(seconds, int64(nanos)).UTC(), true
}
