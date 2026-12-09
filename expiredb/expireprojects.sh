#!/bin/sh
set -eu

script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
recfile=${1:-"$script_dir/projects.rec"}

if [ ! -r "$recfile" ]; then
	echo "error: project record file not readable: $recfile" >&2
	exit 1
fi

cluster=$(sbank cluster list)
if [ -z "$cluster" ]; then
	echo "error: unable to determine cluster from 'sbank cluster list'" >&2
	exit 1
fi

today=$(date -I)
projects=$(recsel -C -R project -t project -e "enddate << '$today'" "$recfile")

printf '%s\n' "$projects" | while IFS= read -r project; do
	[ -n "$project" ] || continue
	sbank project expire -a "$project" -c "$cluster"
done
