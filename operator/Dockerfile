# syntax=docker/dockerfile:1
FROM golang:1.26.12 AS build
WORKDIR /workspace
COPY go.mod go.sum ./
COPY operator/go.mod operator/go.sum ./operator/
RUN cd operator && go mod download
COPY . .
ARG VERSION=dev
RUN cd operator && CGO_ENABLED=0 go build -trimpath \
    -ldflags "-s -w -X main.version=${VERSION}" \
    -o /out/inferbraid-operator ./cmd/operator

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/inferbraid-operator /inferbraid-operator
USER nonroot:nonroot
ENTRYPOINT ["/inferbraid-operator"]
