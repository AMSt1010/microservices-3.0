package handler

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/samber/lo"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	orderv1 "github.com/AMSt1010/microservices-3.0/shared/pkg/openapi/order/v1"
	inventoryv1 "github.com/AMSt1010/microservices-3.0/shared/pkg/proto/inventory/v1"
	paymentv1 "github.com/AMSt1010/microservices-3.0/shared/pkg/proto/payment/v1"
)

// OrderStatus — статус заказа
type OrderStatus string

const (
	OrderStatusPendingPayment OrderStatus = "PENDING_PAYMENT"
	OrderStatusPaid           OrderStatus = "PAID"
	OrderStatusCancelled      OrderStatus = "CANCELLED"
	OrderStatusProcessing     OrderStatus = "PROCESSING"
)

// PaymentMethod — способ оплаты заказа
type PaymentMethod string

const (
	PaymentMethodCard          PaymentMethod = "CARD"
	PaymentMethodSBP           PaymentMethod = "SBP"
	PaymentMethodCreditCard    PaymentMethod = "CREDIT_CARD"
	PaymentMethodInvestorMoney PaymentMethod = "INVESTOR_MONEY"
)

// Order представляет заказ на постройку космического корабля
type Order struct {
	OrderUUID       uuid.UUID
	HullUUID        uuid.UUID
	EngineUUID      uuid.UUID
	ShieldUUID      *uuid.UUID // опциональный
	WeaponUUID      *uuid.UUID // опциональный
	TotalPrice      int64      // в копейках
	TransactionUUID *uuid.UUID
	PaymentMethod   *PaymentMethod
	Status          OrderStatus
	CreatedAt       time.Time
}

// orderStore — хранилище заказов (in-memory)
type orderStore struct {
	mu     sync.RWMutex
	orders map[uuid.UUID]Order
}

// NewOrderStore создаёт новое пустое хранилище заказов
func NewOrderStore() *orderStore {
	return &orderStore{
		orders: make(map[uuid.UUID]Order),
	}
}

// handler реализует интерфейс orderv1.Handler, сгенерированный ogen
type handler struct {
	orderv1.UnimplementedHandler
	inventoryClient inventoryv1.InventoryServiceClient
	paymentClient   paymentv1.PaymentServiceClient
	store           *orderStore
}

// NewHandler создаёт новый обработчик заказов
func NewHandler(
	inventoryClient inventoryv1.InventoryServiceClient,
	paymentClient paymentv1.PaymentServiceClient,
	store *orderStore,
) *handler {
	return &handler{
		inventoryClient: inventoryClient,
		paymentClient:   paymentClient,
		store:           store,
	}
}

// SetupServer создаёт OpenAPI сервер на основе обработчика
func SetupServer(h *handler) (*orderv1.Server, error) {
	return orderv1.NewServer(h)
}

// GetOrder реализует операцию getOrder (пример реализации)
// GET /api/v1/orders/{order_uuid}.
func (h *handler) GetOrder(ctx context.Context, params orderv1.GetOrderParams) (orderv1.GetOrderRes, error) {
	// 1. Найти заказ в store (с блокировкой для thread-safety)
	h.store.mu.RLock()
	order, ok := h.store.orders[params.OrderUUID]
	h.store.mu.RUnlock()

	// 2. Если не найден — логируем и возвращаем 404
	if !ok {
		slog.ErrorContext(ctx, "заказ не найден", slog.String("order_uuid", params.OrderUUID.String()))
		return &orderv1.GetOrderNotFound{
			Code:    http.StatusNotFound,
			Message: "заказ не найден",
		}, nil
	}

	// 3. Преобразовать в DTO и вернуть
	var shieldUUID orderv1.OptNilUUID
	if order.ShieldUUID != nil {
		shieldUUID = orderv1.NewOptNilUUID(*order.ShieldUUID)
	}

	var weaponUUID orderv1.OptNilUUID
	if order.WeaponUUID != nil {
		weaponUUID = orderv1.NewOptNilUUID(*order.WeaponUUID)
	}

	var transactionUUID orderv1.OptNilUUID
	if order.TransactionUUID != nil {
		transactionUUID = orderv1.NewOptNilUUID(*order.TransactionUUID)
	}

	var paymentMethod orderv1.OptNilPaymentMethod
	if order.PaymentMethod != nil {
		paymentMethod = orderv1.NewOptNilPaymentMethod(orderv1.PaymentMethod(*order.PaymentMethod))
	}

	return &orderv1.OrderDto{
		OrderUUID:       order.OrderUUID,
		HullUUID:        order.HullUUID,
		EngineUUID:      order.EngineUUID,
		ShieldUUID:      shieldUUID,
		WeaponUUID:      weaponUUID,
		TotalPrice:      order.TotalPrice,
		TransactionUUID: transactionUUID,
		PaymentMethod:   paymentMethod,
		Status:          orderv1.OrderStatus(order.Status),
		CreatedAt:       order.CreatedAt,
	}, nil
}

func (h *handler) CreateOrder(ctx context.Context, req *orderv1.CreateOrderRequest) (orderv1.CreateOrderRes, error) {
	hullUUID := req.GetHullUUID()
	engineUUID := req.GetEngineUUID()
	if hullUUID == uuid.Nil || engineUUID == uuid.Nil {
		slog.ErrorContext(ctx, "hull_uuid и engine_uuid не могут быть пустыми")
		return &orderv1.CreateOrderBadRequest{
			Code:    http.StatusBadRequest,
			Message: "hull_uuid и engine_uuid не могут быть пустыми",
		}, nil
	}

	partUUIDs, shieldUUID, weaponUUID := collectPartUUIDs(req)

	grpcCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	resp, err := h.inventoryClient.ListParts(grpcCtx, &inventoryv1.ListPartsRequest{
		Uuids: partUUIDs,
	})
	if err != nil {
		slog.ErrorContext(ctx, "ошибка получения деталей из InventoryService", slog.Any("error", err))
		return mapInventoryError(err), nil
	}

	totalPrice, ok := calculateOrderPrice(resp.GetParts())
	if !ok {
		return &orderv1.CreateOrderConflict{
			Code:    http.StatusConflict,
			Message: "как минимум одной детали нет на складе",
		}, nil
	}

	orderUUID := uuid.New()
	newOrder := Order{
		OrderUUID:  orderUUID,
		HullUUID:   hullUUID,
		EngineUUID: engineUUID,
		ShieldUUID: shieldUUID,
		WeaponUUID: weaponUUID,
		TotalPrice: totalPrice,
		Status:     OrderStatusPendingPayment,
		CreatedAt:  time.Now().UTC(),
	}

	h.store.mu.Lock()
	h.store.orders[orderUUID] = newOrder
	h.store.mu.Unlock()

	slog.InfoContext(
		ctx,
		"заказ создан",
		slog.String("order_uuid", orderUUID.String()),
		slog.Int64("total_price", totalPrice),
	)

	return &orderv1.CreateOrderResponse{
		OrderUUID:  orderUUID,
		TotalPrice: totalPrice,
	}, nil
}

func collectPartUUIDs(req *orderv1.CreateOrderRequest) ([]string, *uuid.UUID, *uuid.UUID) {
	uuids := make([]string, 0, 4)
	uuids = append(uuids, req.GetHullUUID().String(), req.GetEngineUUID().String())

	var shieldUUID *uuid.UUID
	if id, ok := req.GetShieldUUID().Get(); ok {
		uuids = append(uuids, id.String())
		shieldUUID = &id
	}

	var weaponUUID *uuid.UUID
	if id, ok := req.GetWeaponUUID().Get(); ok {
		uuids = append(uuids, id.String())
		weaponUUID = &id
	}

	return uuids, shieldUUID, weaponUUID
}

func calculateOrderPrice(parts []*inventoryv1.Part) (int64, bool) {
	var totalPrice int64
	for _, part := range parts {
		if part.GetStockQuantity() <= 0 {
			return 0, false
		}
		totalPrice += part.GetPrice()
	}
	return totalPrice, true
}

func mapInventoryError(err error) orderv1.CreateOrderRes {
	switch status.Code(err) {
	case codes.NotFound:
		return &orderv1.CreateOrderNotFound{
			Code:    http.StatusNotFound,
			Message: "одна или несколько деталей не найдены",
		}
	case codes.InvalidArgument:
		return &orderv1.CreateOrderBadRequest{
			Code:    http.StatusBadRequest,
			Message: "некорректные параметры запроса деталей",
		}
	default:
		return &orderv1.CreateOrderInternalServerError{
			Code:    http.StatusInternalServerError,
			Message: "внутренняя ошибка сервера при получении деталей",
		}
	}
}

func paymentMethodToProto(pM PaymentMethod) paymentv1.PaymentMethod {
	switch pM {
	case PaymentMethodCard:
		return paymentv1.PaymentMethod_PAYMENT_METHOD_CARD
	case PaymentMethodSBP:
		return paymentv1.PaymentMethod_PAYMENT_METHOD_SBP
	case PaymentMethodCreditCard:
		return paymentv1.PaymentMethod_PAYMENT_METHOD_CREDIT_CARD
	case PaymentMethodInvestorMoney:
		return paymentv1.PaymentMethod_PAYMENT_METHOD_INVESTOR_MONEY
	default:
		return paymentv1.PaymentMethod_PAYMENT_METHOD_UNSPECIFIED
	}
}

func (h *handler) rollbackOrderStatus(orderUUID uuid.UUID) {
	h.store.mu.Lock()
	if order, ok := h.store.orders[orderUUID]; ok {
		order.Status = OrderStatusPendingPayment
		h.store.orders[orderUUID] = order
	}
	h.store.mu.Unlock()
}

func mapPaymentError(err error) orderv1.PayOrderRes {
	switch status.Code(err) {
	case codes.InvalidArgument:
		return &orderv1.PayOrderBadRequest{
			Code:    http.StatusBadRequest,
			Message: "неверный формат передачи данных в PayOrder",
		}
	default:
		return &orderv1.PayOrderInternalServerError{
			Code:    http.StatusInternalServerError,
			Message: "ошибка на сервисе PayOrder",
		}
	}
}

func (h *handler) PayOrder(ctx context.Context, req *orderv1.PayOrderRequest, params orderv1.PayOrderParams) (orderv1.PayOrderRes, error) {
	orderUUID := params.OrderUUID

	h.store.mu.Lock()
	order, ok := h.store.orders[orderUUID]
	if !ok {
		h.store.mu.Unlock()
		slog.ErrorContext(ctx, "заказ не найден", slog.String("order_uuid", orderUUID.String()))
		return &orderv1.PayOrderNotFound{
			Code:    http.StatusNotFound,
			Message: "заказ не найден",
		}, nil
	}
	if order.Status != OrderStatusPendingPayment {
		h.store.mu.Unlock()
		slog.ErrorContext(ctx, "статус заказа отличается от PENDING_PAYMENT", slog.String("order_uuid", orderUUID.String()))
		return &orderv1.PayOrderConflict{
			Code:    http.StatusConflict,
			Message: "статус заказа отличается от PENDING_PAYMENT",
		}, nil
	}
	order.Status = OrderStatusProcessing
	h.store.orders[orderUUID] = order
	h.store.mu.Unlock()

	grpcContext, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	res, err := h.paymentClient.PayOrder(grpcContext, &paymentv1.PayOrderRequest{
		OrderUuid:     orderUUID.String(),
		PaymentMethod: paymentMethodToProto(PaymentMethod(req.PaymentMethod)),
	})
	if err != nil {
		slog.ErrorContext(ctx, "ошибка при оплате заказа", slog.Any("error", err))
		h.rollbackOrderStatus(orderUUID)
		return mapPaymentError(err), nil
	}

	transactionUUID, err := uuid.Parse(res.GetTransactionUuid())
	if err != nil {
		slog.ErrorContext(ctx, "некорректный transaction_uuid от PaymentService", slog.Any("error", err))
		h.rollbackOrderStatus(orderUUID)
		return &orderv1.PayOrderInternalServerError{
			Code:    http.StatusInternalServerError,
			Message: "ошибка на сервисе PayOrder",
		}, nil
	}

	h.store.mu.Lock()
	order = h.store.orders[orderUUID]
	order.Status = OrderStatusPaid
	order.TransactionUUID = lo.ToPtr(transactionUUID)
	order.PaymentMethod = lo.ToPtr(PaymentMethod(req.PaymentMethod))
	h.store.orders[order.OrderUUID] = order
	h.store.mu.Unlock()

	slog.InfoContext(
		ctx,
		"заказ успешно оплачен",
		slog.String("order_id", order.OrderUUID.String()),
		slog.String("transaction_id", transactionUUID.String()),
	)

	return &orderv1.PayOrderResponse{
		TransactionUUID: transactionUUID,
	}, nil
}

func (h *handler) CancelOrder(ctx context.Context, params orderv1.CancelOrderParams) (orderv1.CancelOrderRes, error) {
	orderUUID := params.OrderUUID
	h.store.mu.Lock()
	order, ok := h.store.orders[orderUUID]
	if !ok {
		h.store.mu.Unlock()
		slog.ErrorContext(ctx, "Заказ не найден", slog.String("order_uuid", orderUUID.String()))
		return &orderv1.CancelOrderNotFound{
			Code:    http.StatusNotFound,
			Message: "Заказ не найден",
		}, nil
	}
	switch order.Status {
	case OrderStatusPendingPayment:
		order.Status = OrderStatusCancelled
		h.store.orders[orderUUID] = order
	case OrderStatusPaid:
		h.store.mu.Unlock()
		slog.ErrorContext(ctx, "заказ уже оплачен и не может быть отменён", slog.String("order_uuid", orderUUID.String()))
		return &orderv1.CancelOrderConflict{
			Code:    http.StatusConflict,
			Message: "заказ уже оплачен и не может быть отменён",
		}, nil
	case OrderStatusCancelled:
		h.store.mu.Unlock()
		slog.ErrorContext(ctx, "заказ уже отменён", slog.String("order_uuid", orderUUID.String()))
		return &orderv1.CancelOrderConflict{
			Code:    http.StatusConflict,
			Message: "заказ уже отменён",
		}, nil
	case OrderStatusProcessing:
		h.store.mu.Unlock()
		slog.ErrorContext(ctx, "заказ в процессе оплаты и не может быть отменён", slog.String("order_uuid", orderUUID.String()))
		return &orderv1.CancelOrderConflict{
			Code:    http.StatusConflict,
			Message: "заказ в процессе оплаты и не может быть отменён",
		}, nil
	default:
		h.store.mu.Unlock()
		slog.ErrorContext(ctx, "некорректный статус заказа для отмены", slog.String("order_uuid", orderUUID.String()), slog.String("status", string(order.Status)))
		return &orderv1.CancelOrderConflict{
			Code:    http.StatusConflict,
			Message: "заказ не может быть отменён в текущем статусе",
		}, nil
	}
	h.store.mu.Unlock()
	slog.InfoContext(ctx, "заказ успешно отменен", slog.String("order_uuid", order.OrderUUID.String()))
	return &orderv1.CancelOrderResponse{}, nil
}
