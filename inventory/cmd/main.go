package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/reflection"

	inventoryService "github.com/AMSt1010/microservices-3.0/inventory/pkg/service"
	inventoryv1 "github.com/AMSt1010/microservices-3.0/shared/pkg/proto/inventory/v1"
)

const (
	// Адрес сервера
	grpcAddress = ":50051"

	// gRPC keepalive параметры
	grpcMaxConnectionIdle     = 15 * time.Minute // Закрыть idle-соединения (нет активных RPC)
	grpcMaxConnectionAge      = 30 * time.Minute // Принудительная ротация для балансировки
	grpcMaxConnectionAgeGrace = 5 * time.Second  // Время на завершение активных RPC
	grpcKeepaliveTime         = 5 * time.Minute  // Интервал ping'ов для обнаружения мёртвых соединений
	grpcKeepaliveTimeout      = 1 * time.Second  // Таймаут ожидания pong
	grpcMinPingInterval       = 5 * time.Minute  // Минимальный интервал ping'ов от клиента (защита от DoS)
	shutdownTimeout           = 5 * time.Second  // Таймаут на graceful shutdown
)

func main() {
	if err := run(); err != nil {
		slog.Error("критическая ошибка приложения", slog.Any("error", err))
		os.Exit(1)
	}
}

func run() error {
	// Контекст, который отменяется по SIGINT/SIGTERM
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	var lc net.ListenConfig
	lis, err := lc.Listen(ctx, "tcp", grpcAddress)
	if err != nil {
		return fmt.Errorf("не удалось создать listener: %w", err)
	}

	grpcServer := grpc.NewServer(
		grpc.KeepaliveParams(keepalive.ServerParameters{
			MaxConnectionIdle:     grpcMaxConnectionIdle,
			MaxConnectionAge:      grpcMaxConnectionAge,
			MaxConnectionAgeGrace: grpcMaxConnectionAgeGrace,
			Time:                  grpcKeepaliveTime,
			Timeout:               grpcKeepaliveTimeout,
		}),
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{
			MinTime:             grpcMinPingInterval,
			PermitWithoutStream: true, // Разрешить "тёплые" соединения без активных RPC
		}),
	)
	inventoryv1.RegisterInventoryServiceServer(grpcServer, inventoryService.NewServer())

	// Включаем reflection для postman/grpcurl
	reflection.Register(grpcServer)

	// Канал для передачи ошибки запуска/работы сервера
	serverErrCh := make(chan error, 1)

	go func() {
		slog.Info("🚀 gRPC-сервер InventoryService запущен", slog.String("address", grpcAddress))
		if serveErr := grpcServer.Serve(lis); serveErr != nil {
			serverErrCh <- fmt.Errorf("ошибка работы gRPC-сервера: %w", serveErr)
		}
	}()

	// Ждём сигнал от ОС или ошибку сервера
	select {
	case <-ctx.Done():
		slog.Info("🛑 остановка gRPC-сервера InventoryService")
	case serveErr := <-serverErrCh:
		return serveErr
	}

	done := make(chan struct{})
	go func() {
		grpcServer.GracefulStop()
		close(done)
	}()

	select {
	case <-done:
		slog.Info("✅ сервер остановлен штатно")
	case <-time.After(shutdownTimeout):
		slog.Warn("⚠️ таймаут graceful shutdown, принудительная остановка")
		grpcServer.Stop()
	}

	return nil
}
