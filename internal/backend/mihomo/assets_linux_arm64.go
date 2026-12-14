//go:build onehop_bundled && linux && arm64

package mihomo

import _ "embed"

//go:embed coreassets/mihomo-linux-arm64.gz
var coreArchive []byte
