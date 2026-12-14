# syntax=docker/dockerfile:1
# Klei Entertainment's own online stack (login + lobby-v2) for the Switch titles that use it.
# Plain HTTP inside the pod network — Traefik terminates the guest's TLS for the
# login.kleientertainment.com and lobby-v2-*.klei.com names, the same arrangement as
# servers/t17 and the Among Us front.
FROM --platform=$BUILDPLATFORM golang:1.26-alpine@sha256:d8fb4fff81351d1107e8cf6e1e542e556dcb78bb55e70631c65813e4a4e685dd AS build
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -buildvcs=false -ldflags="-s -w" -o /out/kleid ./cmd/kleid

FROM gcr.io/distroless/static@sha256:4c2cd1dee442c9a99924a378c7c126fac8fef14771579ef567c3f2bdd7a5122a
COPY --from=build /out/kleid /kleid
USER nonroot:nonroot
EXPOSE 22640 22641
ENTRYPOINT ["/kleid"]
