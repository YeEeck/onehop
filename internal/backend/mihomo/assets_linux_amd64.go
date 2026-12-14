//go:build onehop_bundled && linux && amd64

package mihomo

import _ "embed"

// coreArchive is the gzipped mihomo build for linux/amd64, produced by
// scripts/fetch-core.sh into coreassets/ before the bundled build runs.
//
//go:embed coreassets/mihomo-linux-amd64.gz
var coreArchive []byte
