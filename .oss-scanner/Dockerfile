FROM golang:1.27.5-bookworm

# MongoDB from its signed repository, the tools the test environment script
# uses, and writable directories for UID 1000.
RUN set -eux; \
    apt-get update; \
    apt-get install -y --no-install-recommends ca-certificates curl gnupg iproute2 netcat-openbsd openssl procps; \
    curl -fsSL --proto "=https" https://pgp.mongodb.com/server-8.0.asc \
        | gpg --dearmor -o /usr/share/keyrings/mongodb-server-8.0.gpg; \
    echo "deb [ signed-by=/usr/share/keyrings/mongodb-server-8.0.gpg ] https://repo.mongodb.org/apt/debian bookworm/mongodb-org/8.0 main" \
        > /etc/apt/sources.list.d/mongodb-org-8.0.list; \
    apt-get update; \
    apt-get install -y --no-install-recommends mongodb-org-server mongodb-mongosh; \
    rm -rf /var/lib/apt/lists/*; \
    install -d -o 1000 -g 1000 \
        /src \
        /home/1000/.cache/go-build \
        /home/1000/go/bin \
        /home/1000/go/pkg/mod

# Pinned NATS server for the event bus.
RUN GOBIN=/usr/local/bin go install github.com/nats-io/nats-server/v2@v2.15.4

# Configure writable Go directories.
ENV HOME=/home/1000
ENV GOPATH=/home/1000/go
ENV GOCACHE=/home/1000/.cache/go-build
ENV GOMODCACHE=/home/1000/go/pkg/mod
ENV GOTOOLCHAIN=local
ENV PATH=/home/1000/go/bin:$PATH

WORKDIR /src

# Download dependencies while network is available.
COPY --chown=1000:1000 go.mod go.sum ./

USER 1000:1000

RUN go mod download

# Copy the source with correct ownership.
COPY --chown=1000:1000 . .

# Disable network-based dependency resolution.
ENV GOPROXY=off
ENV GOSUMDB=off

# Build everything, including the test binaries, and the certificate tool
# that .oss-scanner/test-env.sh uses.
RUN go build ./... \
    && go vet -tags=test ./... \
    && go build -o /home/1000/go/bin/cert-tool ./tools/cert-tool

# Check the offline test environment with tests that need only MongoDB and
# NATS. Left out: CQL stores (need ScyllaDB), the NATS reconnect test (needs
# Docker) and snippet-service tests that need a device simulator.
RUN test_env="$(.oss-scanner/test-env.sh start)" || { status=$?; .oss-scanner/test-env.sh stop; exit $status; }; \
    eval "$test_env" \
    && go test -tags=test -p 1 -timeout=30m $(go list -tags=test \
        ./coap-gateway/coapconv/... \
        ./identity-store/... \
        ./pkg/... \
        ./resource-aggregate/... \
        ./snippet-service/... \
        | grep -v -e /cqldb -e /nats/subscriber -e /snippet-service/service -e /snippet-service/updater) \
    ; status=$?; .oss-scanner/test-env.sh stop; exit $status

CMD ["/bin/bash"]
