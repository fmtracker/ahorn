FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /ahorn .

FROM scratch
# For HTTPS to Discord and femme.
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build /ahorn /ahorn
USER 65534:65534
# All state is in PostgreSQL: set AHORN_DATABASE_URL. The sign-in pages listen here when
# AHORN_WEB_LISTEN=:5883.
EXPOSE 5883
ENTRYPOINT ["/ahorn"]
