all:
	go build -o quick-pod ./cmd/podcast
	go build -o quick-pod-server ./cmd/server

server:
	go build -o quick-pod-server ./cmd/server