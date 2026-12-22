#!/usr/bin/env bash
# Records the real MusicBrainz responses the tests replay. Tests never call the service.
set -euo pipefail

out=$(dirname "$(dirname "$(readlink -f "${BASH_SOURCE[0]}")")")/tests/fixtures/musicbrainz
mkdir -p "$out"
agent="femme/0.1.0 ( https://github.com/fmtracker/femme )"

# get <file> <path> [name=value...]
get() {
  local file=$1 path=$2
  shift 2
  local args=()
  for pair in "$@"; do args+=(--data-urlencode "$pair"); done
  # The service answers 503 when busy, often for a while.
  for attempt in $(seq 30); do
    sleep 3
    if curl -sSf -A "$agent" --get "https://musicbrainz.org$path" \
      --data-urlencode fmt=json "${args[@]}" -o "$out/$file.tmp"; then
      mv "$out/$file.tmp" "$out/$file"
      echo "$file"
      return
    fi
    sleep $((attempt < 6 ? attempt * 5 : 30))
  done
  echo "gave up on $file" >&2
  return 1
}

include=artist-credits+releases+release-groups+genres
get genres.json /ws/2/genre/all limit=100 offset=0
get search-hyperballad-post.json /ws/2/recording limit=25 'query=recording:"Hyperballad" AND artist:"Björk" AND release:"Post"'
get search-roads-dummy.json /ws/2/recording limit=25 'query=recording:"Roads" AND artist:"Portishead" AND release:"Dummy"'
get recording-roads.json /ws/2/recording/8a49dba0-253a-4535-b87f-78bb035336ce "inc=${include//+/ }"
get artist-portishead.json /ws/2/artist/8f6bd1e4-fbe1-4f50-aa9b-94c450ec0f11 inc=genres
get search-tag-trip-hop.json /ws/2/artist limit=25 'query=tag:"trip hop"'
