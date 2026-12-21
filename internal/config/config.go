package config

import (
	"fmt"
	"log/slog"
	"net"
	"reflect"
	"strconv"
	"time"

	"github.com/go-playground/validator/v10"
	"github.com/go-playground/validator/v10/non-standard/validators"
	"github.com/ilyakaznacheev/cleanenv"
)

type Config struct {
	HTTPAddr                string        `env:"HTTP_ADDR" env-required:"true" validate:"notblank,listen_addr"`
	HTTPReadTimeout         time.Duration `env:"HTTP_READ_TIMEOUT" env-required:"true" validate:"gt=0"`
	HTTPReadHeaderTimeout   time.Duration `env:"HTTP_READ_HEADER_TIMEOUT" env-required:"true" validate:"gt=0"`
	HTTPWriteTimeout        time.Duration `env:"HTTP_WRITE_TIMEOUT" env-required:"true" validate:"gt=0"`
	HTTPIdleTimeout         time.Duration `env:"HTTP_IDLE_TIMEOUT" env-required:"true" validate:"gt=0"`
	LogLevel                slog.Level    `env:"LOG_LEVEL" env-required:"true"`
	ShutdownTimeout         time.Duration `env:"SHUTDOWN_TIMEOUT" env-required:"true" validate:"gt=0"`
	DatabaseURL             string        `env:"DATABASE_URL" env-required:"true" validate:"notblank"`
	DatabaseMaxConns        int32         `env:"DATABASE_MAX_CONNS" env-required:"true" validate:"gte=1"`
	DatabaseMinConns        int32         `env:"DATABASE_MIN_CONNS" env-required:"true" validate:"gte=0,ltefield=DatabaseMaxConns"`
	DatabaseMaxConnLifetime time.Duration `env:"DATABASE_MAX_CONN_LIFETIME" env-required:"true" validate:"gt=0"`
	DatabaseConnectTimeout  time.Duration `env:"DATABASE_CONNECT_TIMEOUT" env-required:"true" validate:"gt=0"`
	DatabaseQueryTimeout    time.Duration `env:"DATABASE_QUERY_TIMEOUT" env-required:"true" validate:"gt=0"`
	IdempotencyTTL          time.Duration `env:"IDEMPOTENCY_TTL" env-required:"true" validate:"gt=0"`
	OTelServiceName         string        `env:"OTEL_SERVICE_NAME" env-required:"true" validate:"notblank"`
	OTelEndpoint            string        `env:"OTEL_EXPORTER_OTLP_ENDPOINT" env-required:"true" validate:"http_url"`
	OTelProtocol            string        `env:"OTEL_EXPORTER_OTLP_PROTOCOL" env-required:"true" validate:"oneof=grpc http/protobuf"`
	OTelResourceAttributes  string        `env:"OTEL_RESOURCE_ATTRIBUTES" env-required:"true" validate:"notblank"`
	OTelSampler             string        `env:"OTEL_TRACES_SAMPLER" env-required:"true" validate:"oneof=always_on always_off parentbased_always_on parentbased_always_off traceidratio parentbased_traceidratio"`
	OTelSamplerArg          float64       `env:"OTEL_TRACES_SAMPLER_ARG" env-default:"1" validate:"gte=0,lte=1"`
	PositionCheckInterval   time.Duration `env:"POSITION_CHECK_INTERVAL" env-default:"30s" validate:"gt=0"`
	PositionStaleAfter      time.Duration `env:"POSITION_STALE_AFTER" env-default:"60s" validate:"gt=0"`
	PositionWorkers         int           `env:"POSITION_WORKERS" env-default:"4" validate:"gte=1"`
	PositionQueueSize       int           `env:"POSITION_QUEUE_SIZE" env-default:"100" validate:"gte=1"`
	PushHTTPURL             string        `env:"PUSH_HTTP_URL" env-required:"true" validate:"http_url"`
	PushRequestTimeout      time.Duration `env:"PUSH_REQUEST_TIMEOUT" env-default:"1s" validate:"gt=0"`
	ServiceVersion          string        `env:"SERVICE_VERSION" env-default:"dev" validate:"notblank"`

	GRPCAddr             string        `env:"GRPC_ADDR" env-required:"true" validate:"notblank,listen_addr"`
	PushTransport        string        `env:"PUSH_TRANSPORT" env-default:"grpc" validate:"oneof=grpc http"`
	PushGRPCAddr         string        `env:"PUSH_GRPC_ADDR" env-required:"true" validate:"notblank,listen_addr"`
	BrokerBrokers        []string      `env:"BROKER_BROKERS" env-required:"true" env-separator:"," validate:"min=1,dive,notblank,listen_addr"`
	BrokerDialAddress    string        `env:"BROKER_DIAL_ADDRESS" validate:"omitempty,listen_addr"`
	BrokerTimeout        time.Duration `env:"BROKER_TIMEOUT" env-default:"3s" validate:"gt=0"`
	TripEventsTopic      string        `env:"TRIP_EVENTS_TOPIC" env-default:"trip.events.v1" validate:"notblank"`
	TripCommandsTopic    string        `env:"TRIP_COMMANDS_TOPIC" env-default:"trip.commands.v1" validate:"notblank"`
	TripCommandsDLQTopic string        `env:"TRIP_COMMANDS_DLQ_TOPIC" env-default:"trip.commands.v1.dlq" validate:"notblank"`
	ConsumerGroup        string        `env:"CONSUMER_GROUP" env-default:"trip-service" validate:"notblank"`
	ConsumerWorkers      int           `env:"CONSUMER_WORKERS" env-default:"3" validate:"gt=0"`
	ConsumerBatchSize    int           `env:"CONSUMER_BATCH_SIZE" env-default:"100" validate:"gt=0"`
	CommandTimeout       time.Duration `env:"COMMAND_TIMEOUT" env-default:"5s" validate:"gt=0"`

	PushRetryMaxAttempts  int           `env:"PUSH_RETRY_MAX_ATTEMPTS" env-default:"3" validate:"gt=0"`
	PushBackoffInitial    time.Duration `env:"PUSH_BACKOFF_INITIAL" env-default:"100ms" validate:"gt=0"`
	PushBackoffMax        time.Duration `env:"PUSH_BACKOFF_MAX" env-default:"2s" validate:"gtefield=PushBackoffInitial"`
	PushBackoffMultiplier float64       `env:"PUSH_BACKOFF_MULTIPLIER" env-default:"2" validate:"gte=1"`
	PushBackoffJitter     float64       `env:"PUSH_BACKOFF_JITTER" env-default:"0.2" validate:"gte=0,lte=1"`
	PushRateLimitRPS      float64       `env:"PUSH_RATE_LIMIT_RPS" env-default:"10" validate:"gt=0"`
	PushRateLimitBurst    int           `env:"PUSH_RATE_LIMIT_BURST" env-default:"10" validate:"gt=0"`
	OutboxPollInterval    time.Duration `env:"OUTBOX_POLL_INTERVAL" env-default:"1s" validate:"gt=0"`
	OutboxBatchSize       int           `env:"OUTBOX_BATCH_SIZE" env-default:"20" validate:"gt=0"`
}

func Load() (Config, error) {
	var cfg Config
	if err := cleanenv.ReadEnv(&cfg); err != nil {
		return Config{}, fmt.Errorf("read config: %w", err)
	}

	validate := validator.New()
	validate.RegisterTagNameFunc(func(field reflect.StructField) string {
		return field.Tag.Get("env")
	})
	if err := validate.RegisterValidation("notblank", validators.NotBlank); err != nil {
		return Config{}, fmt.Errorf("register config validation: %w", err)
	}
	if err := validate.RegisterValidation("listen_addr", validListenAddr); err != nil {
		return Config{}, fmt.Errorf("register config validation: %w", err)
	}
	if err := validate.Struct(cfg); err != nil {
		return Config{}, fmt.Errorf("validate config: %w", err)
	}
	return cfg, nil
}

func validListenAddr(field validator.FieldLevel) bool {
	_, port, err := net.SplitHostPort(field.Field().String())
	if err != nil {
		return false
	}
	portNumber, err := strconv.Atoi(port)
	return err == nil && portNumber >= 1 && portNumber <= 65535
}
