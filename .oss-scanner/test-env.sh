#!/usr/bin/env bash
# Starts the services the hub tests need (MongoDB and NATS) and prints the
# environment the tests read, the way `make env` and the hub-test image do,
# but without Docker and without network access.
#
#   test_env="$(.oss-scanner/test-env.sh start)" && eval "$test_env" &&
#     go test -tags=test -p 1 ./identity-store/service/...
#   status=$?
#   .oss-scanner/test-env.sh stop
#   exit $status
#
# Check the status of start before evaluating its output: on failure it prints
# nothing and the tests would run without the environment. Keep the status of
# the tests, stop succeeds anyway.
#
# Tests that need an IoT device simulator (iotivity-lite) or ScyllaDB are not
# covered: neither is available in the image.
set -euo pipefail
# The directory holds private keys of the test certificates: keep it private.
umask 077

ENV_DIR="${HUB_TEST_ENV_DIR:-/tmp/hub-test-env}"
CERT_DIR="${ENV_DIR}/certs"
KEY_DIR="${ENV_DIR}/privKeys"
CLOUD_SID="${TEST_CLOUD_SID:-adebc667-1f2b-41e3-bf5c-6d6eabc68cc6}"
SRC_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
SIGN_ALG=ECDSA-SHA256
CURVE=P256

log() {
	echo "test-env: $*" >&2
}

generate_certificates() {
	# The marker is written only after every file was generated, so an
	# interrupted run starts again from scratch.
	[[ -f "${CERT_DIR}/.complete" ]] && return
	rm -rf "${CERT_DIR}"
	mkdir -p "${CERT_DIR}/device"
	local common=(--cert.signatureAlgorithm="${SIGN_ALG}" --cert.ellipticCurve="${CURVE}")
	cert-tool --cmd.generateRootCA --outCert="${CERT_DIR}/root_ca.crt" --outKey="${CERT_DIR}/root_ca.key" \
		--cert.subject.cn=RootCA --cert.validFrom=2000-01-01T12:00:00Z --cert.validFor=876000h "${common[@]}" >/dev/null
	cert-tool --cmd.generateCertificate --outCert="${CERT_DIR}/http.crt" --outKey="${CERT_DIR}/http.key" \
		--cert.subject.cn=localhost --cert.san.domain=localhost --cert.san.ip=127.0.0.1 \
		--signerCert="${CERT_DIR}/root_ca.crt" --signerKey="${CERT_DIR}/root_ca.key" "${common[@]}" >/dev/null
	cert-tool --cmd.generateIdentityCertificate="${CLOUD_SID}" --outCert="${CERT_DIR}/coap.crt" --outKey="${CERT_DIR}/coap.key" \
		--cert.san.domain=localhost --cert.san.ip=127.0.0.1 \
		--signerCert="${CERT_DIR}/root_ca.crt" --signerKey="${CERT_DIR}/root_ca.key" "${common[@]}" >/dev/null
	cat "${CERT_DIR}/http.crt" "${CERT_DIR}/http.key" >"${CERT_DIR}/mongo.key"
	cp "${CERT_DIR}/root_ca.crt" "${CERT_DIR}/device/dpsca.pem"
	cp "${CERT_DIR}/root_ca.key" "${CERT_DIR}/device/dpscakey.pem"
	cert-tool --cmd.generateIntermediateCA --cert.basicConstraints.maxPathLen=0 --cert.subject.cn=intermediateCA \
		--signerCert="${CERT_DIR}/device/dpsca.pem" --signerKey="${CERT_DIR}/device/dpscakey.pem" \
		--outCert="${CERT_DIR}/device/intermediatecacrt.pem" --outKey="${CERT_DIR}/device/intermediatecakey.pem" "${common[@]}" >/dev/null
	cert-tool --cmd.generateCertificate --cert.subject.cn=mfg --cert.san.domain=localhost --cert.san.ip=127.0.0.1 \
		--signerCert="${CERT_DIR}/device/intermediatecacrt.pem" --signerKey="${CERT_DIR}/device/intermediatecakey.pem" \
		--outCert="${CERT_DIR}/device/mfgcrt.pem" --outKey="${CERT_DIR}/device/mfgkey.pem" "${common[@]}" >/dev/null
	cert-tool --cmd.generateRootCA --cert.subject.cn=RootCA --cert.validFrom=2000-01-01T12:00:00Z --cert.validFor=876000h \
		--outCert="${CERT_DIR}/device/root_ca_alt.crt" --outKey="${CERT_DIR}/device/root_ca_alt.key" "${common[@]}" >/dev/null
	touch "${CERT_DIR}/.complete"
}

generate_private_keys() {
	[[ -f "${KEY_DIR}/.complete" ]] && return
	rm -rf "${KEY_DIR}"
	mkdir -p "${KEY_DIR}"
	openssl genrsa -out "${KEY_DIR}/idTokenKey.pem" 4096 2>/dev/null
	openssl ecparam -name prime256v1 -genkey -noout -out "${KEY_DIR}/accessTokenKey.pem"
	openssl ecparam -name prime256v1 -genkey -noout -out "${KEY_DIR}/m2mAccessTokenKey.pem"
	touch "${KEY_DIR}/.complete"
}

wait_for() {
	local name=$1
	shift
	for _ in $(seq 1 60); do
		if "$@" >/dev/null 2>&1; then
			return 0
		fi
		sleep 1
	done
	log "${name} did not start"
	return 1
}

mongo_shell() {
	mongosh --quiet --tls --tlsCAFile "${CERT_DIR}/root_ca.crt" --tlsCertificateKeyFile "${CERT_DIR}/mongo.key" \
		"mongodb://localhost:27017/?directConnection=true" "$@"
}

start_mongo() {
	if ! mongo_shell --eval "db.adminCommand('ping')" >/dev/null 2>&1; then
		mkdir -p "${ENV_DIR}/mongo"
		mongod --fork --logpath "${ENV_DIR}/mongo.log" --dbpath "${ENV_DIR}/mongo" --bind_ip localhost --port 27017 \
			--replSet rs0 --wiredTigerCacheSizeGB 1 \
			--tlsMode requireTLS --tlsCAFile "${CERT_DIR}/root_ca.crt" --tlsCertificateKeyFile "${CERT_DIR}/mongo.key" >/dev/null
		wait_for mongod mongo_shell --eval "db.adminCommand('ping')"
	fi
	# A running mongod may come from an interrupted start: always make sure
	# the replica set is initiated and has a primary.
	mongo_shell --eval "try { rs.status() } catch (e) { rs.initiate({_id: 'rs0', members: [{_id: 0, host: 'localhost:27017'}]}) }" >/dev/null
	wait_for "mongod primary" mongo_shell --eval "if (!db.hello().isWritablePrimary) { quit(1) }"
}

# Succeeds when the process is the nats-server this script started for the
# name (checked by its command line, so a reused PID does not count).
nats_is_ours() {
	local pid=$1 name=$2
	[[ "${pid}" =~ ^[0-9]+$ ]] && [[ -r "/proc/${pid}/cmdline" ]] &&
		tr '\0' ' ' <"/proc/${pid}/cmdline" | grep -qF -- "--store_dir ${ENV_DIR}/jetstream/${name} "
}

# Succeeds when our nats-server has logged that it is ready, that is, it
# listens on its port.
nats_ready() {
	local pid=$1 name=$2
	nats_is_ours "${pid}" "${name}" && grep -q "Server is ready" "${ENV_DIR}/${name}.log" 2>/dev/null
}

# Stops our nats-server recorded in the PID file and removes the file.
stop_nats() {
	local name=$1
	local pidfile="${ENV_DIR}/${name}.pid"
	[[ -f "${pidfile}" ]] || return 0
	local pid
	pid=$(cat "${pidfile}")
	if nats_is_ours "${pid}" "${name}"; then
		kill "${pid}" 2>/dev/null || true
		for _ in $(seq 1 30); do
			kill -0 "${pid}" 2>/dev/null || break
			sleep 1
		done
	fi
	rm -f "${pidfile}"
}

start_nats() {
	local name=$1 port=$2
	local pidfile="${ENV_DIR}/${name}.pid" logfile="${ENV_DIR}/${name}.log"
	if [[ -f "${pidfile}" ]] && nats_ready "$(cat "${pidfile}")" "${name}"; then
		return
	fi
	# A server from an interrupted start that is not ready: stop it first.
	stop_nats "${name}"
	rm -f "${logfile}"
	mkdir -p "${ENV_DIR}/jetstream/${name}"
	# Detach from stdout: callers read the environment with "$(... start)".
	nats-server --jetstream --store_dir "${ENV_DIR}/jetstream/${name}" --addr localhost --port "${port}" \
		--tls --tlsverify --tlscert="${CERT_DIR}/http.crt" --tlskey="${CERT_DIR}/http.key" --tlscacert="${CERT_DIR}/root_ca.crt" \
		--log "${logfile}" </dev/null >/dev/null 2>&1 &
	local pid=$!
	# Record the PID right away, so that stop finds the server in any case.
	echo "${pid}" >"${pidfile}"
	for _ in $(seq 1 60); do
		if ! kill -0 "${pid}" 2>/dev/null; then
			log "nats-server ${name} exited, see ${logfile}"
			return 1
		fi
		if nats_ready "${pid}" "${name}"; then
			return 0
		fi
		sleep 1
	done
	log "nats-server ${name} did not start, see ${logfile}"
	return 1
}

# The default path is predictable: refuse a directory of another user before
# reading anything from it.
check_env_dir_owner() {
	if [[ -e "${ENV_DIR}" && ( ! -d "${ENV_DIR}" || -L "${ENV_DIR}" || ! -O "${ENV_DIR}" ) ]]; then
		log "${ENV_DIR} is not a directory owned by the current user"
		return 1
	fi
}

prepare_env_dir() {
	check_env_dir_owner
	mkdir -p "${ENV_DIR}"
	check_env_dir_owner
	chmod 700 "${ENV_DIR}"
}

print_environment() {
	local -a vars=(
		"TEST_CLOUD_SID=${CLOUD_SID}"
		"LISTEN_FILE_CA_POOL=${CERT_DIR}/root_ca.crt"
		"LISTEN_FILE_CERT_DIR_PATH=${CERT_DIR}"
		"LISTEN_FILE_CERT_NAME=http.crt"
		"LISTEN_FILE_CERT_KEY_NAME=http.key"
		"TEST_COAP_GW_CERT_FILE=${CERT_DIR}/coap.crt"
		"TEST_COAP_GW_KEY_FILE=${CERT_DIR}/coap.key"
		"TEST_ROOT_CA_CERT=${CERT_DIR}/root_ca.crt"
		"TEST_ROOT_CA_KEY=${CERT_DIR}/root_ca.key"
		"TEST_DPS_ROOT_CA_CERT_ALT=${CERT_DIR}/device/root_ca_alt.crt"
		"TEST_DPS_ROOT_CA_KEY_ALT=${CERT_DIR}/device/root_ca_alt.key"
		"TEST_DPS_INTERMEDIATE_CA_CERT=${CERT_DIR}/device/intermediatecacrt.pem"
		"TEST_DPS_INTERMEDIATE_CA_KEY=${CERT_DIR}/device/intermediatecakey.pem"
		"TEST_OAUTH_SERVER_ID_TOKEN_PRIVATE_KEY=${KEY_DIR}/idTokenKey.pem"
		"TEST_OAUTH_SERVER_ACCESS_TOKEN_PRIVATE_KEY=${KEY_DIR}/accessTokenKey.pem"
		"M2M_OAUTH_SERVER_PRIVATE_KEY=${KEY_DIR}/m2mAccessTokenKey.pem"
		"TEST_HTTP_GW_WWW_ROOT=${SRC_DIR}/http-gateway/web/public"
		"TEST_DATABASE=mongodb"
	)
	local var
	# Quote the values so that the output can be evaluated by sh and bash.
	for var in "${vars[@]}"; do
		printf "export %s='%s'\n" "${var%%=*}" "$(printf '%s' "${var#*=}" | sed "s/'/'\\\\''/g")"
	done
}

stop() {
	[[ -e "${ENV_DIR}" ]] || return 0
	check_env_dir_owner
	for name in nats nats-cloud-connector; do
		stop_nats "${name}"
	done
	if [[ -d "${ENV_DIR}/mongo" ]]; then
		mongod --shutdown --dbpath "${ENV_DIR}/mongo" >/dev/null 2>&1 || true
	fi
}

case "${1:-}" in
start)
	prepare_env_dir
	generate_certificates
	generate_private_keys
	start_mongo
	start_nats nats 4222
	start_nats nats-cloud-connector 34222
	log "MongoDB (localhost:27017) and NATS (localhost:4222, localhost:34222) are running"
	print_environment
	;;
env)
	print_environment
	;;
stop)
	stop
	;;
*)
	echo "usage: $0 start|env|stop" >&2
	exit 2
	;;
esac
