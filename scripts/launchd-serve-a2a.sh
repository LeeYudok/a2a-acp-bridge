#!/bin/sh
# launchd 사용자 에이전트로 serve-a2a 를 상주시킨다(#76).
# 목표: 위임한 작업이 실행 프로세스가 죽거나 맥이 재시작돼도 완료까지 이어지게 한다.
#   serve-a2a 는 시작할 때와 -recover-interval 마다 주인 잃은 작업을 넘겨받는다.
#
# 사용법: scripts/launchd-serve-a2a.sh install | uninstall | status
#
# install 은 다음을 한다.
#   - 서버 토큰 파일이 없으면 만든다(600, 값은 출력하지 않는다).
#   - 지금 셸의 PATH 를 plist 에 담는다. launchd 의 기본 PATH 로는 agy·codex·claude 를 찾지 못한다.
#   - plist 를 쓰고 bootout → bootstrap 으로 다시 올린 뒤 /healthz 를 확인한다.
set -eu

LABEL="com.doksam.dok3orchestrator.serve-a2a"
BIN="${DOK3_BIN:-$HOME/.local/bin/dok3orchestrator}"
ADDR="${DOK3_SERVE_ADDR:-127.0.0.1:8765}"
INTERVAL="${DOK3_RECOVER_INTERVAL:-30s}"
DATA_DIR="$HOME/.local/share/dok3orchestrator"
TOKEN_FILE="$DATA_DIR/serve-a2a.token"
LOG_DIR="$HOME/Library/Logs/dok3orchestrator"
PLIST="$HOME/Library/LaunchAgents/$LABEL.plist"
DOMAIN="gui/$(id -u)"

# healthz 를 칠 주소. 호스트를 생략했거나 와일드카드면 루프백으로 친다.
case "$ADDR" in
:*) HEALTH_ADDR="127.0.0.1$ADDR" ;;
0.0.0.0:*) HEALTH_ADDR="127.0.0.1:${ADDR#0.0.0.0:}" ;;
*) HEALTH_ADDR="$ADDR" ;;
esac

xml_escape() {
	printf '%s' "$1" | sed -e 's/&/\&amp;/g' -e 's/</\&lt;/g' -e 's/>/\&gt;/g'
}

# write_plist 는 임시 파일에 쓰고 plutil 검사를 통과해야 $PLIST 로 바꾼다
write_plist() {
	mkdir -p "$(dirname "$PLIST")" "$LOG_DIR" "$DATA_DIR"
	tmp="$PLIST.tmp.$$"
	cat >"$tmp" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key><string>$LABEL</string>
	<key>ProgramArguments</key>
	<array>
		<string>$(xml_escape "$BIN")</string>
		<string>serve-a2a</string>
		<string>-addr</string><string>$(xml_escape "$ADDR")</string>
		<string>-recover-interval</string><string>$(xml_escape "$INTERVAL")</string>
	</array>
	<key>EnvironmentVariables</key>
	<dict>
		<key>HOME</key><string>$(xml_escape "$HOME")</string>
		<key>PATH</key><string>$(xml_escape "$PATH")</string>
		<key>A2A_SERVER_TOKEN_FILE</key><string>$(xml_escape "$TOKEN_FILE")</string>
	</dict>
	<key>WorkingDirectory</key><string>$(xml_escape "$HOME")</string>
	<key>RunAtLoad</key><true/>
	<key>KeepAlive</key><true/>
	<key>ThrottleInterval</key><integer>10</integer>
	<key>ProcessType</key><string>Background</string>
	<key>StandardOutPath</key><string>$(xml_escape "$LOG_DIR/serve-a2a.log")</string>
	<key>StandardErrorPath</key><string>$(xml_escape "$LOG_DIR/serve-a2a.log")</string>
</dict>
</plist>
EOF
	if ! plutil -lint "$tmp" >/dev/null; then
		rm -f "$tmp"
		echo "plist 검사 실패 — 기존 설정을 그대로 둔다" >&2
		return 1
	fi
	mv -f "$tmp" "$PLIST"
}

ensure_token() {
	mkdir -p "$DATA_DIR"
	if [ ! -s "$TOKEN_FILE" ]; then
		(umask 077 && openssl rand -hex 32 >"$TOKEN_FILE")
	fi
	chmod 600 "$TOKEN_FILE"
}

# unload 는 서비스를 내리고 launchd 에서 사라질 때까지(최대 10초) 기다린다
unload() {
	launchctl bootout "$DOMAIN/$LABEL" 2>/dev/null || return 0
	i=0
	while launchctl print "$DOMAIN/$LABEL" >/dev/null 2>&1 && [ $i -lt 20 ]; do
		i=$((i + 1))
		sleep 0.5
	done
}

healthz_code() {
	curl -s --max-time 3 -o /dev/null -w '%{http_code}' "http://$HEALTH_ADDR/healthz" || true
}

wait_healthz() {
	i=0
	while [ $i -lt 20 ]; do
		code=$(healthz_code)
		if [ "$code" = "200" ]; then
			echo "healthz: 200 (http://$HEALTH_ADDR/healthz)"
			return 0
		fi
		i=$((i + 1))
		sleep 1
	done
	echo "healthz 실패 — 로그: $LOG_DIR/serve-a2a.log" >&2
	tail -n 20 "$LOG_DIR/serve-a2a.log" >&2 || true
	return 1
}

case "${1:-}" in
install)
	[ -x "$BIN" ] || { echo "바이너리가 없다: $BIN" >&2; exit 1; }
	ensure_token
	backup=""
	if [ -f "$PLIST" ]; then
		backup="$PLIST.prev"
		cp -p "$PLIST" "$backup"
	fi
	write_plist
	unload
	launchctl bootstrap "$DOMAIN" "$PLIST"
	echo "설치: $PLIST"
	if ! wait_healthz; then
		# 깨진 에이전트가 KeepAlive 로 계속 재시작하지 않게 내리고, 이전 설정이 있으면 되돌린다
		unload
		if [ -n "$backup" ]; then
			mv -f "$backup" "$PLIST"
			launchctl bootstrap "$DOMAIN" "$PLIST" && echo "이전 설정으로 되돌림: $PLIST" >&2
		else
			rm -f "$PLIST"
		fi
		exit 1
	fi
	rm -f "$backup"
	;;
uninstall)
	unload
	rm -f "$PLIST"
	echo "제거: $PLIST (토큰 파일 $TOKEN_FILE 과 로그는 남긴다)"
	;;
status)
	launchctl print "$DOMAIN/$LABEL" 2>/dev/null | grep -E '^\s*(state|pid|last exit code) =' || echo "등록되지 않음: $LABEL"
	echo "healthz: $(healthz_code)"
	;;
*)
	echo "사용법: $0 install | uninstall | status" >&2
	exit 2
	;;
esac
