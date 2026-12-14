#!/bin/sh
# Render deploy/emqx/emqx.conf.tpl -> emqx.conf.rendered
# Secret lấy từ env INGEST_SHARED_SECRET (default changeme-ingest).
set -e
cd "$(dirname "$0")"
: "${INGEST_SHARED_SECRET:=changeme-ingest}"
sed 's/@@INGEST_SHARED_SECRET@@/'"$INGEST_SHARED_SECRET"'/g' \
  emqx/emqx.conf.tpl > emqx/emqx.conf.rendered
echo "rendered emqx/emqx.conf.rendered (secret $(printf '%s' "$INGEST_SHARED_SECRET" | wc -c) bytes)"
