package service

import (
	"context"
	"log/slog"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	paymentv1 "github.com/AMSt1010/microservices-3.0/shared/pkg/proto/payment/v1"
)

// server реализует gRPC сервис оплаты
type server struct {
	paymentv1.UnimplementedPaymentServiceServer
}

// NewServer создаёт новый экземпляр сервера оплаты
func NewServer() *server {
	return &server{}
}

// PayOrder обрабатывает оплату заказа
func (s *server) PayOrder(
	ctx context.Context,
	req *paymentv1.PayOrderRequest,
) (*paymentv1.PayOrderResponse, error) {
	orderID := req.GetOrderUuid()
	if orderID == "" {
		return nil, status.Error(codes.InvalidArgument, "OrderUuid не может быть пустым")
	}

	paymentMethod := req.GetPaymentMethod()
	if paymentMethod == paymentv1.PaymentMethod_PAYMENT_METHOD_UNSPECIFIED {
		return nil, status.Errorf(codes.InvalidArgument, "Не указан метод оплаты для заказа %s", orderID)
	}

	_, err := uuid.Parse(orderID)
	if err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "Неверный формат orderID для заказа %s", orderID)
	}

	transactionUUID := uuid.NewString()
	slog.InfoContext(
		ctx,
		"оплата прошла успешно",
		slog.String("order_uuid", orderID),
		slog.String("transaction_uuid", transactionUUID),
	)

	return &paymentv1.PayOrderResponse{
		TransactionUuid: transactionUUID,
	}, nil
}
