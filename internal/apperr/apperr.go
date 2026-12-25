// Package apperr 定义统一的错误码与 HTTP 映射。
//
// 后端只回错误码（Code）+ 一句人话（Message）+ 可选提示（Hint），
// 前端按 Code 决定交互（重试 / 换站 / 提示登录 / 展示详情），文案不走后端。
package apperr

import (
	"context"
	"errors"
	"net/http"
)

// Code 是稳定的机器可读错误码，前端与日志都依赖它。
type Code string

const (
	CodeInvalidInput Code = "invalid_input"
	CodeNotFound     Code = "not_found"
	CodeNoSites      Code = "no_sites"
	CodeConflict     Code = "conflict"
	CodeAuth         Code = "auth"
	CodeCanceled     Code = "canceled"

	CodeBlocked    Code = "blocked"
	CodeNetwork    Code = "network"
	CodeHTTPStatus Code = "http_status"

	CodeParse      Code = "parse"
	CodeNoStream   Code = "no_stream"
	CodeNoVariant  Code = "no_variant"
	CodeNoSegments Code = "no_segments"

	CodeFFmpegMissing Code = "ffmpeg_missing"
	CodeFFmpegFailed  Code = "ffmpeg_failed"
	CodeIO            Code = "io"
	CodeInternal      Code = "internal"
)

// Error 是携带错误码的应用错误。
type Error struct {
	Code    Code
	Message string
	Hint    string
	Err     error
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return e.Message
	}
	if e.Err != nil {
		return e.Err.Error()
	}
	return string(e.Code)
}

func (e *Error) Unwrap() error { return e.Err }

// New 构造一个没有底层错误的错误。
func New(code Code, message string) *Error {
	return &Error{Code: code, Message: message}
}

// Wrap 包装底层错误；message 为空时沿用底层错误的文本。
func Wrap(code Code, message string, err error) *Error {
	if err == nil {
		return nil
	}
	if message == "" {
		message = err.Error()
	}
	return &Error{Code: code, Message: message, Err: err}
}

// Hint 追加一条可操作的提示，返回自身便于链式调用。
func (e *Error) Hintf(hint string) *Error {
	if e != nil {
		e.Hint = hint
	}
	return e
}

// CodeOf 取错误码；未知错误一律 internal。
func CodeOf(err error) Code {
	if err == nil {
		return ""
	}
	var ae *Error
	if errors.As(err, &ae) {
		return ae.Code
	}
	if errors.Is(err, context.Canceled) {
		return CodeCanceled
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return CodeNetwork
	}
	return CodeInternal
}

// MessageOf 取人话文本。
func MessageOf(err error) string {
	if err == nil {
		return ""
	}
	var ae *Error
	if errors.As(err, &ae) {
		if ae.Message != "" {
			return ae.Message
		}
		if ae.Err != nil {
			return ae.Err.Error()
		}
		return string(ae.Code)
	}
	return err.Error()
}

// HintOf 取提示。
func HintOf(err error) string {
	var ae *Error
	if errors.As(err, &ae) {
		return ae.Hint
	}
	return ""
}

// HTTPStatus 把错误码映射成响应状态。
func HTTPStatus(err error) int {
	switch CodeOf(err) {
	case CodeInvalidInput:
		return http.StatusBadRequest
	case CodeAuth:
		return http.StatusUnauthorized
	case CodeNotFound:
		return http.StatusNotFound
	case CodeNoSites:
		return http.StatusPreconditionFailed
	case CodeConflict:
		return http.StatusConflict
	case CodeCanceled:
		return 499 // 客户端主动取消，非标准但语义明确
	case CodeBlocked:
		return http.StatusTooManyRequests
	case CodeNetwork, CodeHTTPStatus:
		return http.StatusBadGateway
	case CodeParse, CodeNoStream, CodeNoVariant, CodeNoSegments:
		return http.StatusUnprocessableEntity
	case CodeFFmpegMissing, CodeFFmpegFailed, CodeIO, CodeInternal:
		return http.StatusInternalServerError
	default:
		return http.StatusInternalServerError
	}
}

// IsCanceled 判断是否用户取消。
func IsCanceled(err error) bool {
	return errors.Is(err, context.Canceled) || CodeOf(err) == CodeCanceled
}
