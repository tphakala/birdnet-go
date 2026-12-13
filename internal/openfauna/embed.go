package openfauna

import _ "embed"

// The embedded artifacts are a vendored copy of the compiled OpenFauna dataset
// (https://github.com/tphakala/openfauna), with the large translations and metadata files gzipped.
// They are committed directly and embedded as-is, matching how this project embeds
// other large data assets. See README.md for the command that regenerates them from
// an openfauna checkout.

//go:embed data/translations.csv.gz
var translationsGz []byte

//go:embed data/metadata.jsonl.gz
var metadataGz []byte

//go:embed data/sources.json
var sourcesJSON []byte

//go:embed data/manifest.json
var manifestJSON []byte

// aliasesJSON is the compiled OpenFauna taxonomic alias map (legacy scientific
// or newer model label name -> canonical scientific name). It is small, so it is
// embedded uncompressed to keep the vendored diff reviewable. See CanonicalName for how it is applied.
//
//go:embed data/aliases.json
var aliasesJSON []byte

//go:embed data/locales.txt
var localesList []byte

//go:embed data/SOURCE.txt
var dataSource []byte

//go:embed supplementary_sources.json
var supplementarySourcesJSON []byte
