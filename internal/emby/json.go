package emby

import (
	"encoding/json"
	"io"
)

// decodeJSON reads at most 256 MiB, so a broken server cannot exhaust memory.
func decodeJSON(r io.Reader, out any) error {
	return json.NewDecoder(io.LimitReader(r, 256<<20)).Decode(out)
}
