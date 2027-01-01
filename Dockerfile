FROM --platform=$BUILDPLATFORM golang:1.25-alpine AS builder
ARG TARGETARCH
WORKDIR /app
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux GOARCH=$TARGETARCH go build -o /onelab-api .

FROM alpine:latest
RUN apk add --no-cache ca-certificates docker-cli \
	&& update-ca-certificates
WORKDIR /app
COPY --from=builder /onelab-api /onelab-api
EXPOSE 8080
CMD ["/onelab-api"]
