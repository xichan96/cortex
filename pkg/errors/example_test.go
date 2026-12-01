package errors_test

import (
	stderrors "errors"
	"fmt"

	corterrors "github.com/xichan96/cortex/pkg/errors"
)

// ExampleError_Is classifies a wrapped error by its stable cortex code: the
// message may be specialised at the wrap site, but errors.Is matches the code.
func ExampleError_Is() {
	err := corterrors.EC_TOOL_NOT_FOUND.Wrap(stderrors.New("tool bash"))
	fmt.Println(stderrors.Is(err, corterrors.EC_TOOL_NOT_FOUND))
	fmt.Println(stderrors.Is(err, corterrors.EC_TOOL_EXECUTION_FAILED))
	// Output:
	// true
	// false
}

// ExampleIsRetryable separates retryable transport failures from permanent
// input errors.
func ExampleIsRetryable() {
	fmt.Println(corterrors.IsRetryable(corterrors.EC_NETWORK_ERROR))
	fmt.Println(corterrors.IsRetryable(corterrors.EC_TOOL_NOT_FOUND))
	fmt.Println(corterrors.IsRetryable(nil))
	// Output:
	// true
	// false
	// false
}
