#!/usr/bin/env bash
# Registry side of the :edge replacement, shared by _image.yml (package tasmofleet) and _builder-image.yml
# (package tasmofleet-builder), so the two images cannot drift apart again (#1543). The decision which
# manifests may be deleted stays in scripts/edge-cleanup.mjs (unit-tested, #728); this script only reads the
# registries and carries the decision out.
#
#   edge-cleanup.sh previous PACKAGE   before the push: remember what :edge points to now (ghcr and, when
#                                      DOCKERHUB=true, Docker Hub) as ghcr_edge, ghcr_edge_kids, dh_edge and
#                                      dh_edge_kids in $GITHUB_OUTPUT. Read-only; a lookup that fails gives an
#                                      empty value, and an empty value means nothing is deleted later.
#   edge-cleanup.sh delete PACKAGE     after the push: delete the manifests the old edge pointed to, except every
#                                      digest a tag points to now or that a tagged index lists as a child (#728).
#                                      A lookup that fails ends the script before any delete.
#
# Environment: OWNER, DOCKERHUB (true when the Docker Hub copy is pushed), DOCKERHUB_USERNAME; for delete also
# GH_TOKEN (gh), DOCKERHUB_TOKEN, GHCR_EDGE, GHCR_EDGE_KIDS, DH_EDGE, DH_EDGE_KIDS (the outputs of previous).
# A single-platform image (the builder) has no children: its kids list is empty and only the index is a candidate.
set -u
cmd=${1:-}
pkg=${2:-}
[ -n "$pkg" ] && { [ "$cmd" = previous ] || [ "$cmd" = delete ]; } || {
	echo "usage: edge-cleanup.sh previous|delete PACKAGE" >&2
	exit 2
}
here=$(cd "$(dirname "$0")" && pwd)

previous() {
	digest() { docker buildx imagetools inspect "$1" --format '{{json .Manifest}}' 2>/dev/null | jq -r '.digest // empty'; }
	# the per-platform manifests an index points to (space separated)
	kids() { docker buildx imagetools inspect "$1" --format '{{json .Manifest}}' 2>/dev/null | jq -r '[.manifests[]?.digest] | join(" ")'; }
	ghcr="ghcr.io/$(echo "$OWNER" | tr 'A-Z' 'a-z')/$pkg"
	{
		echo "ghcr_edge=$(digest "$ghcr:edge")"
		echo "ghcr_edge_kids=$(kids "$ghcr:edge")"
		if [ "${DOCKERHUB:-}" = true ]; then
			dh="docker.io/$(echo "$DOCKERHUB_USERNAME" | tr 'A-Z' 'a-z')/$pkg"
			echo "dh_edge=$(digest "$dh:edge")"
			echo "dh_edge_kids=$(kids "$dh:edge")"
		fi
	} >>"${GITHUB_OUTPUT:-/dev/stdout}"
}

delete() {
	set -euo pipefail
	work=$(mktemp -d)
	trap 'rm -rf "$work"' EXIT
	digest() { docker buildx imagetools inspect "$1" --format '{{json .Manifest}}' | jq -r '.digest // empty'; }
	# the per-platform manifests an index points to, as a JSON array (empty for a single-platform image)
	kids() { docker buildx imagetools inspect "$1" --format '{{json .Manifest}}' | jq -c '[.manifests[]?.digest]'; }
	# tagged_json REPO LISTING: LISTING is [{digest, tags}], every tagged index of REPO as the registry
	# lists it; :edge is resolved from the registry too (a listing can lag behind a push). Prints
	# [{digest, tags, kids}].
	tagged_json() {
		edge=$(digest "$1:edge")
		[ -n "$edge" ] || {
			echo "$1:edge does not resolve after the push" >&2
			return 1
		}
		jq -c --arg edge "$edge" '. + [{digest: $edge, tags: ["edge"]}] | .[]' "$2" | while read -r entry; do
			d=$(jq -r .digest <<<"$entry")
			k=$(kids "$1@$d")
			jq -c --argjson k "$k" '. + {kids: $k}' <<<"$entry"
		done | jq -s .
	}
	# decide PREVIOUS_DIGESTS TAGGED_FILE: prints the digests to delete, one per line
	decide() {
		# shellcheck disable=SC2086 # PREVIOUS_DIGESTS is a space-separated list
		jq -n --slurpfile t "$2" '{candidates: $ARGS.positional, tagged: $t[0]}' --args $1 |
			node "$here/edge-cleanup.mjs" | jq -r '.[]'
	}
	owner=$(echo "$OWNER" | tr 'A-Z' 'a-z')
	ghcr="ghcr.io/$owner/$pkg"
	if [ -n "$GHCR_EDGE" ]; then
		api="/users/$owner/packages/container/$pkg/versions"
		gh api --paginate "$api?per_page=100" |
			jq -s '[.[][] | {id, digest: .name, tags: (.metadata.container.tags // [])}]' >"$work/ghcr-versions.json"
		jq '[.[] | select(.tags | length > 0) | {digest, tags}]' "$work/ghcr-versions.json" >"$work/ghcr-listing.json"
		tagged_json "$ghcr" "$work/ghcr-listing.json" >"$work/ghcr-tagged.json"
		todo=$(decide "$GHCR_EDGE $GHCR_EDGE_KIDS" "$work/ghcr-tagged.json")
		echo "ghcr: the previous edge had $(echo "$GHCR_EDGE $GHCR_EDGE_KIDS" | wc -w) manifests, $(echo "$todo" | wc -w) are unused and deleted, the rest are still used by a tag"
		for d in $todo; do
			id=$(jq -r --arg d "$d" '.[] | select(.digest == $d) | .id' "$work/ghcr-versions.json")
			if [ -n "$id" ] && gh api -X DELETE "$api/$id"; then
				echo "ghcr: deleted the previous edge manifest $d"
			else
				echo "::warning::ghcr: could not delete the previous edge manifest $d"
			fi
		done
	fi
	if [ "${DOCKERHUB:-}" = true ] && [ -n "$DH_EDGE" ]; then
		user=$(echo "$DOCKERHUB_USERNAME" | tr 'A-Z' 'a-z')
		# Tags are listed publicly: one entry per tag with the digest it points to.
		url="https://hub.docker.com/v2/repositories/$user/$pkg/tags?page_size=100"
		: >"$work/dh-tags.ndjson"
		while [ -n "$url" ] && [ "$url" != null ]; do
			page=$(curl -fsS "$url")
			echo "$page" | jq -c '.results[] | {name, digest}' >>"$work/dh-tags.ndjson"
			url=$(echo "$page" | jq -r '.next')
		done
		jq -s 'group_by(.digest) | map({digest: .[0].digest, tags: map(.name)})' "$work/dh-tags.ndjson" >"$work/dh-listing.json"
		tagged_json "docker.io/$user/$pkg" "$work/dh-listing.json" >"$work/dh-tagged.json"
		todo=$(decide "$DH_EDGE $DH_EDGE_KIDS" "$work/dh-tagged.json")
		echo "Docker Hub: the previous edge had $(echo "$DH_EDGE $DH_EDGE_KIDS" | wc -w) manifests, $(echo "$todo" | wc -w) are unused and deleted, the rest are still used by a tag"
		if [ -n "$todo" ]; then
			token=$(curl -fsS -u "$DOCKERHUB_USERNAME:$DOCKERHUB_TOKEN" \
				"https://auth.docker.io/token?service=registry.docker.io&scope=repository:$user/$pkg:pull,push,delete" | jq -r .token)
		fi
		for d in $todo; do
			code=$(curl -s -o /dev/null -w '%{http_code}' -X DELETE -H "Authorization: Bearer $token" \
				"https://registry-1.docker.io/v2/$user/$pkg/manifests/$d")
			case "$code" in
			202 | 200) echo "Docker Hub: deleted the previous edge manifest $d" ;;
			*) echo "::warning::Docker Hub: deleting the previous edge manifest $d answered $code" ;;
			esac
		done
	fi
}

"$cmd"
