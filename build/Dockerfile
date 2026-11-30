# Use multi-stage builds

FROM golang:1.24.4
ENV GO111MODULE auto
COPY . /go/src/app

WORKDIR /go/src/app

# RUN go get -d -v
RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -mod=vendor ./cmd/cortex

FROM alpine:3.17.10
# The standalone server is meant to be useful immediately: git/jq/rg/file and
# bash cover common coding-agent shell commands. Cortex's shell interpreter
# still works without any of these.
RUN apk add -U tzdata ca-certificates bash git jq ripgrep file \
    && ln -sf /usr/share/zoneinfo/Asia/Shanghai /etc/localtime \
    && mkdir -p /workspace /data/sessions

COPY --from=0 /go/src/app/cortex /go/bin/cortex

WORKDIR /workspace
# Container-friendly defaults. Publish only the port you need and set
# CORTEX_HTTP_TOKEN before exposing the server outside a trusted network.
ENV CORTEX_ADDR=0.0.0.0:8080 \
    CORTEX_WORKSPACE=/workspace \
    CORTEX_SESSION_DIR=/data/sessions

EXPOSE 8080
VOLUME ["/data"]

ENTRYPOINT ["/go/bin/cortex"]
CMD ["-mode", "serve"]
