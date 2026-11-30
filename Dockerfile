# Build stage
FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /pressure .

# Runtime stage: distroless includes CA certificates for HTTPS calls to Open-Meteo
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /pressure /pressure
ENV PORT=8080
EXPOSE 8080
USER nonroot:nonroot
ENTRYPOINT ["/pressure"]
