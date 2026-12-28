#!/usr/bin/env bash
# Checks from outside that a livesim2 server is up: its certificates, its live media at the
# current time, and what the SGAI and C2PA demo pages need. The nightly dashcheck run checks the
# MPDs and segments in depth.
#
# usage: scripts/check-production.sh [host]
#
# ATTEMPTS and PAUSE (seconds) say how often a failing check is tried, so that a restart of the
# server does not count as an outage.
#
# The requests are chosen to leave the usage metrics alone as far as possible: HEAD does not count
# as a page view, and the only stream is one without URL options, so a run adds one client to
# those of the day but none to those of an option.
set -uo pipefail

host=${1:-livesim2.dashif.org}
attempts=${ATTEMPTS:-3}
pause=${PAUSE:-90}

cert_days=14
# The production server also has the host name of livesim1.
cert_hosts=("$host")
if [ "$host" = livesim2.dashif.org ]; then
	cert_hosts+=(livesim.dashif.org)
fi
stream=livesim2/testpic_2s
segment_s=2

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

# get path [curl options] leaves the body in $tmp/body and the HTTP status in $code (000 if there is none)
get() {
	local path=$1
	shift
	rm -f "$tmp/body"
	code=$(curl -s -m 10 -o "$tmp/body" -w '%{http_code}' "$@" "https://$host/$path")
}

# check_get path text: the response has the text
check_get() {
	get "$1"
	check_body "$1" "$2"
}

# check_body path text checks what get left
check_body() {
	if [ "$code" != 200 ]; then
		echo "FAIL /$1: HTTP status $code"
		return 1
	fi
	if ! grep -q -- "$2" "$tmp/body"; then
		echo "FAIL /$1: no $2 in the response"
		return 1
	fi
	echo "ok   /$1"
}

check_head() {
	get "$1" -I
	if [ "$code" != 200 ]; then
		echo "FAIL /$1: HTTP status $code"
		return 1
	fi
	echo "ok   /$1"
}

check_cert() {
	if ! echo | openssl s_client -connect "$1:443" -servername "$1" 2>/dev/null |
		openssl x509 -noout -checkend $((cert_days * 86400)) >/dev/null 2>&1; then
		echo "FAIL certificate of $1: missing, or expires within $cert_days days"
		return 1
	fi
	echo "ok   certificate of $1 valid for $cert_days days or more"
}

# check_segment representation min_bytes: the latest complete segment is there
check_segment() {
	local nr=$(($(date +%s) / segment_s - 2)) size
	get "$stream/$1/$nr.m4s"
	size=$(($(cat "$tmp/body" 2>/dev/null | wc -c)))
	if [ "$code" != 200 ] || [ $size -lt "$2" ]; then
		echo "FAIL live segment $1/$nr.m4s: HTTP status $code, $size bytes"
		return 1
	fi
	echo "ok   live segment $1/$nr.m4s: $size bytes"
}

# check_too_early: a segment that starts in about 10 s is not there yet, or the clock of the server is ahead
check_too_early() {
	local nr=$(($(date +%s) / segment_s + 5))
	get "$stream/V300/$nr.m4s"
	if [ "$code" != 425 ]; then
		echo "FAIL future segment V300/$nr.m4s: HTTP status $code, expected 425"
		return 1
	fi
	echo "ok   future segment V300/$nr.m4s: HTTP status 425"
}

check_live() {
	local failed=0
	get "$stream/Manifest.mpd"
	if [ "$code" = 429 ]; then
		# Runners share addresses, so other jobs can use up the requests of this one.
		echo "skip live media: the server is up, but this address has reached its request limit"
		return 0
	fi
	check_body "$stream/Manifest.mpd" 'type="dynamic"' || failed=1
	check_segment V300 20000 || failed=1
	check_segment A48 5000 || failed=1
	check_too_early || failed=1
	return $failed
}

check_all() {
	local failed=0 h
	check_get version '"Version"' || failed=1
	if [ "$code" = 000 ]; then
		return 1 # no answer, so the other checks would only wait for their timeouts
	fi
	grep '"Version"' "$tmp/body"
	for h in "${cert_hosts[@]}"; do
		check_cert "$h" || failed=1
	done
	check_live || failed=1
	check_head sgai/demo/ || failed=1
	check_get api/sgai/ads '"durationMs"' || failed=1
	check_head c2pa/demo/ || failed=1
	check_head c2pa/demo/dashjs/dash.all.min.js || failed=1
	check_get c2pa/testca.pem 'BEGIN CERTIFICATE' || failed=1
	return $failed
}

for ((i = 1; i <= attempts; i++)); do
	echo "attempt $i of $attempts: $host"
	if check_all; then
		exit 0
	fi
	if [ "$i" -lt "$attempts" ]; then
		sleep "$pause"
	fi
done
echo "$host failed $attempts checks in a row"
exit 1
