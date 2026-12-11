#!/usr/bin/env bash
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.."
protoc -I . -I "$(dirname "$(command -v protoc)")/../include" \
  --go_out=. --go_opt=paths=source_relative \
  --go-grpc_out=. --go-grpc_opt=paths=source_relative \
  --grpc-gateway_out=. --grpc-gateway_opt=paths=source_relative,grpc_api_configuration=api/gateway.yaml \
  api/lab/v1/lab.proto
