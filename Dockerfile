# Imagen del backend (la usa el ambiente de pruebas en Render; sirve igual para producción).
# Build estático (sin CGO): lib/pq y el resto de las dependencias son Go puro.
FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/api ./cmd/api

# distroless/static trae certificados CA (S3, Gemini, Google, Apple) y corre sin root.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/api /api
ENV PORT=8080
EXPOSE 8080
ENTRYPOINT ["/api"]
