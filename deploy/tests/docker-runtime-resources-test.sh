#!/bin/sh
set -eu

# docker-runtime-resources-test.sh checks embedded assets and the runtime
# image layout. Pass a local image name to exercise replacement and rollback
# in a disposable container without mounting any host data.

repo_root=$(CDPATH= cd -- "$(dirname -- "$0")/../.." && pwd)
cd "$repo_root"

# fail reports a missing runtime resource and exits with a diagnostic for CI
# logs.
fail() {
  printf 'docker runtime resources test failed: %s\n' "$1" >&2
  exit 1
}

# assert_line checks a complete source line after removing leading
# indentation. Indented go:embed directives are accepted, while different
# paths or arguments still fail with a diagnostic.
assert_line() {
  file=$1
  line=$2
  sed 's/^[[:space:]]*//' "$file" | grep -Fqx "$line" || fail "$file is missing: $line"
}

test -s backend/internal/modelcatalog/model_supplements.json || \
  fail 'model supplements are missing or empty'
test -s backend/internal/modelcatalog/catalog.json.gz || \
  fail 'embedded models.dev catalog is missing or empty'
test -s backend/internal/modelcatalog/LICENSE.models.dev || \
  fail 'models.dev license is missing or empty'

# The binary embeds official model supplements and the offline catalog. Both
# source resources and their embedding directives must remain available at
# build time.
assert_line backend/internal/modelcatalog/catalog.go '//go:embed model_supplements.json'
assert_line backend/internal/modelcatalog/catalog.go '//go:embed catalog.json.gz'

for recipe in Dockerfile Dockerfile.goreleaser; do
  assert_line "$recipe" 'chown tokenrouter:tokenrouter /app/bin /app/data && \'
  assert_line "$recipe" 'ln -s /app/bin/tokenrouter /app/tokenrouter && \'
  assert_line "$recipe" 'ln -s /app/tokenrouter /app/sub2api'
  assert_line "$recipe" 'CMD ["/app/tokenrouter"]'
done

if [ "$#" -gt 0 ]; then
  # Use the real entrypoint so the file operations run as the application.
  docker run --rm --pull=never --network none "$1" sh -ec '
    test "$(id -u)" = 1000
    test ! -w /app
    test ! -w /app/docker-entrypoint.sh
    test -w /app/data
    exe=$(readlink -f /app/tokenrouter)
    test "$exe" = /app/bin/tokenrouter
    test "$(readlink -f /app/sub2api)" = "$exe"
    stage=$(mktemp -d /app/bin/.tokenrouter-update-XXXXXX)
    cp "$exe" "$stage/tokenrouter"
    chmod 755 "$stage/tokenrouter"
    mv "$exe" "$exe.backup"
    mv "$stage/tokenrouter" "$exe"
    /app/tokenrouter -version
    mv -f "$exe.backup" "$exe"
    /app/sub2api -version
  '
fi

printf 'docker runtime resources test passed\n'
