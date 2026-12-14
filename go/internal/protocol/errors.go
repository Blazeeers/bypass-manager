package protocol

// Коды ошибок JSON-RPC и стабильные причины в error.data.kind (§4.4).
// Зеркалирует ERROR_CODES Python-эталона; kind стабилен для клиента.
const (
	ErrParse          = -32700
	ErrInvalidRequest = -32600
	ErrMethodNotFound = -32601
	ErrInvalidParams  = -32602
	ErrInternal       = -32603

	ErrAPIIncompatible    = -32001
	ErrBusy               = -32002
	ErrStaleRevision      = -32003
	ErrPermissionDenied   = -32004
	ErrResyncRequired     = -32005
	ErrOperationConflict  = -32006
	ErrOutcomeUnknown     = -32007
	ErrUpdateInProgress   = -32008
	ErrDataIncompatible   = -32009
	ErrVerifyFailed       = -32010
	ErrFeatureUnavailable = -32011
	ErrResponseTooLarge   = -32012
)

// ErrorKind — стабильная причина ошибки (значение error.data.kind).
type ErrorKind string

// Ключи ошибок.
const (
	KindParseError         ErrorKind = "PARSE_ERROR"
	KindInvalidRequest     ErrorKind = "INVALID_REQUEST"
	KindMethodNotFound     ErrorKind = "METHOD_NOT_FOUND"
	KindInvalidParams      ErrorKind = "INVALID_PARAMS"
	KindInternalError      ErrorKind = "INTERNAL_ERROR"
	KindAPIIncompatible    ErrorKind = "API_INCOMPATIBLE"
	KindBusy               ErrorKind = "BUSY"
	KindStaleRevision      ErrorKind = "STALE_REVISION"
	KindPermissionDenied   ErrorKind = "PERMISSION_DENIED"
	KindResyncRequired     ErrorKind = "RESYNC_REQUIRED"
	KindOperationConflict  ErrorKind = "OPERATION_CONFLICT"
	KindOutcomeUnknown     ErrorKind = "OUTCOME_UNKNOWN"
	KindUpdateInProgress   ErrorKind = "UPDATE_IN_PROGRESS"
	KindDataIncompatible   ErrorKind = "DATA_INCOMPATIBLE"
	KindVerifyFailed       ErrorKind = "VERIFY_FAILED"
	KindFeatureUnavailable ErrorKind = "FEATURE_UNAVAILABLE"
	KindResponseTooLarge   ErrorKind = "RESPONSE_TOO_LARGE"
)

// ErrorCodes — kind → код JSON-RPC.
var ErrorCodes = map[ErrorKind]int{
	KindParseError:         ErrParse,
	KindInvalidRequest:     ErrInvalidRequest,
	KindMethodNotFound:     ErrMethodNotFound,
	KindInvalidParams:      ErrInvalidParams,
	KindInternalError:      ErrInternal,
	KindAPIIncompatible:    ErrAPIIncompatible,
	KindBusy:               ErrBusy,
	KindStaleRevision:      ErrStaleRevision,
	KindPermissionDenied:   ErrPermissionDenied,
	KindResyncRequired:     ErrResyncRequired,
	KindOperationConflict:  ErrOperationConflict,
	KindOutcomeUnknown:     ErrOutcomeUnknown,
	KindUpdateInProgress:   ErrUpdateInProgress,
	KindDataIncompatible:   ErrDataIncompatible,
	KindVerifyFailed:       ErrVerifyFailed,
	KindFeatureUnavailable: ErrFeatureUnavailable,
	KindResponseTooLarge:   ErrResponseTooLarge,
}

// KindByCode — обратное отображение код → kind.
var KindByCode = func() map[int]ErrorKind {
	m := make(map[int]ErrorKind, len(ErrorCodes))
	for kind, code := range ErrorCodes {
		m[code] = kind
	}
	return m
}()

// Error — ошибка IPC с стабильным kind и локализуемым сообщением.
// Реализует error; используется диспетчером и обработчиками.
type Error struct {
	Kind    ErrorKind
	Message string
	// Data — произвольные данные ошибки (error.data в JSON-RPC).
	Data any
}

// Error реализует error.
func (e *Error) Error() string {
	return string(e.Kind) + ": " + e.Message
}

// Code возвращает код JSON-RPC для kind ошибки.
func (e *Error) Code() int {
	if code, ok := ErrorCodes[e.Kind]; ok {
		return code
	}
	return ErrInternal
}

// Конструкторы стандартных ошибок.
func NewError(kind ErrorKind, message string) *Error {
	return &Error{Kind: kind, Message: message}
}

func ParseError(message string) *Error     { return NewError(KindParseError, message) }
func InvalidRequest(message string) *Error { return NewError(KindInvalidRequest, message) }
func InvalidParams(message string) *Error  { return NewError(KindInvalidParams, message) }
func InternalError(message string) *Error  { return NewError(KindInternalError, message) }

func MethodNotFound(name string) *Error {
	return NewError(KindMethodNotFound, "метод не найден: "+name)
}

// AsError извлекает *Error из произвольной ошибки; ok=false — чужая ошибка.
func AsError(err error) (*Error, bool) {
	if err == nil {
		return nil, false
	}
	e, ok := err.(*Error)
	return e, ok
}
