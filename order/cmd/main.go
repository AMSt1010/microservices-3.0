package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"

	orderHandler "github.com/AMSt1010/microservices-3.0/order/pkg/handler"
	inventoryv1 "github.com/AMSt1010/microservices-3.0/shared/pkg/proto/inventory/v1"
	paymentv1 "github.com/AMSt1010/microservices-3.0/shared/pkg/proto/payment/v1"
)

const (
	inventoryServiceAddress = "localhost:50051"
	paymentServiceAddress   = "localhost:50052"

	httpPort = "8080"

	// Таймауты для HTTP-сервера
	readHeaderTimeout = 5 * time.Second
	readTimeout       = 15 * time.Second
	writeTimeout      = 15 * time.Second
	idleTimeout       = 60 * time.Second
	shutdownTimeout   = 10 * time.Second

	// gRPC клиент keepalive параметры
	grpcKeepaliveTime    = 5 * time.Minute // Интервал ping'ов для обнаружения мёртвого сервера
	grpcKeepaliveTimeout = 1 * time.Second // Таймаут ожидания pong
)

func main() {
	if err := run(); err != nil {
		slog.Error("критическая ошибка приложения", slog.Any("error", err))
		os.Exit(1)
	}
}

func run() error {
	// Создание gRPC-соединения с InventoryService
	inventoryConn, err := grpc.NewClient(
		inventoryServiceAddress,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithKeepaliveParams(keepalive.ClientParameters{
			Time:                grpcKeepaliveTime,    // Интервал ping'ов
			Timeout:             grpcKeepaliveTimeout, // Таймаут ожидания pong
			PermitWithoutStream: true,                 // Пинговать даже без активных RPC
		}),
	)
	if err != nil {
		return fmt.Errorf("не удалось подключиться к InventoryService: %w", err)
	}
	defer func() {
		if closeErr := inventoryConn.Close(); closeErr != nil {
			slog.Error("ошибка закрытия соединения с InventoryService", slog.Any("error", closeErr))
		}
	}()

	// Создание gRPC-соединения с PaymentService
	paymentConn, err := grpc.NewClient(
		paymentServiceAddress,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithKeepaliveParams(keepalive.ClientParameters{
			Time:                grpcKeepaliveTime,    // Интервал ping'ов
			Timeout:             grpcKeepaliveTimeout, // Таймаут ожидания pong
			PermitWithoutStream: true,                 // Пинговать даже без активных RPC
		}),
	)
	if err != nil {
		return fmt.Errorf("не удалось подключиться к PaymentService: %w", err)
	}
	defer func() {
		if closeErr := paymentConn.Close(); closeErr != nil {
			slog.Error("ошибка закрытия соединения с PaymentService", slog.Any("error", closeErr))
		}
	}()

	// Создаём хранилище и обработчик
	store := orderHandler.NewOrderStore()
	h := orderHandler.NewHandler(
		inventoryv1.NewInventoryServiceClient(inventoryConn),
		paymentv1.NewPaymentServiceClient(paymentConn),
		store,
	)

	// Создаём OpenAPI-сервер
	orderServer, err := orderHandler.SetupServer(h)
	if err != nil {
		return fmt.Errorf("ошибка создания сервера OpenAPI: %w", err)
	}

	server := &http.Server{
		Addr:              net.JoinHostPort("", httpPort),
		Handler:           orderServer,
		ReadHeaderTimeout: readHeaderTimeout, // Защита от Slowloris атаки
		ReadTimeout:       readTimeout,       // Лимит на чтение всего запроса
		WriteTimeout:      writeTimeout,      // Лимит на запись ответа
		IdleTimeout:       idleTimeout,       // Таймаут keep-alive соединений
	}

	// Контекст, который отменяется по SIGINT/SIGTERM
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	// Канал для передачи ошибки запуска сервера в main-поток
	serverErrCh := make(chan error, 1)

	// Запускаем сервер в отдельной горутине
	go func() {
		slog.Info("🚀 HTTP-сервер запущен", slog.String("port", httpPort))
		if listenErr := server.ListenAndServe(); listenErr != nil && !errors.Is(listenErr, http.ErrServerClosed) {
			serverErrCh <- fmt.Errorf("ошибка работы HTTP-сервера: %w", listenErr)
		}
	}()

	// Ждём сигнал от ОС или ошибку запуска/работы сервера
	select {
	case <-ctx.Done():
		slog.Info("🛑 получен сигнал завершения работы сервера...")
	case serveErr := <-serverErrCh:
		return serveErr
	}

	// Создаём контекст для graceful shutdown
	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancelShutdown()

	if err := server.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("ошибка при остановке сервера: %w", err)
	}

	slog.Info("✅ сервер остановлен")
	return nil
}
