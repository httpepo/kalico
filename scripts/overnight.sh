#!/bin/bash
# Kalico — unattended first start.
#
# Waits until typst, pdftotext and the two Ollama models are installed and
# config/READY exists (written once the personal configs are in place), then
# rebuilds the binary, checks the setup (onboard + an apply dry run with an
# empty queue), installs the launchd agents (hourly collect + match, apply
# daemon) and keeps the Mac awake for 12 hours. When a step fails it waits for
# config/READY to change and tries again.
#
#   bash scripts/overnight.sh        # leave the Terminal window open
#   tail -f data/logs/overnight.log  # progress
#   ./bin/job-engine launchd uninstall   # stop everything
set -u
cd "$(dirname "$0")/.." || exit 1
mkdir -p data/logs
echo "Kalico: running in the background — progress in data/logs/overnight.log. Leave this window open."
exec >>data/logs/overnight.log 2>&1
export PATH="/opt/homebrew/bin:/usr/local/bin:/usr/local/go/bin:$PATH"
log() { echo "$(date '+%F %T') $*"; }

caffeinate -i -w $$ &

log "waiting for typst, pdftotext and the Ollama models (qwen3:8b, qwen3-embedding:0.6b)"
until command -v typst >/dev/null && command -v pdftotext >/dev/null &&
	ollama list 2>/dev/null | grep -q '^qwen3:8b ' &&
	ollama list 2>/dev/null | grep -q '^qwen3-embedding:0.6b '; do
	sleep 60
done
log "tools and models ready"

tried=""
while :; do
	stamp=$(cat config/READY 2>/dev/null)
	if [ -n "$stamp" ] && [ "$stamp" != "$tried" ]; then
		tried=$stamp
		log "config/READY $stamp: building"
		if make build; then
			./bin/job-engine onboard
			if ./bin/job-engine apply --dry-run && ./bin/job-engine launchd install; then
				log "launchd agents installed: collect + match every hour, apply daemon running"
				break
			fi
		fi
		log "a step failed; waiting for config/READY to change"
	fi
	sleep 60
done

log "keeping the Mac awake for 12 hours"
exec caffeinate -i -t 43200
