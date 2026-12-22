package instance

import (
	"errors"

	"github.com/zaentrum/zae/internal/exitcode"
	"github.com/zaentrum/zae/internal/oidc"
)

// SessionFailure is what a command makes of an error of Token or Authorize:
// the exit code, and the word its line opens with. A renewal the identity
// provider gave no answer to has refused nothing; a later try may work.
func SessionFailure(err error) (code int, word string) {
	var none *oidc.NoAnswerError
	if errors.As(err, &none) {
		return exitcode.Undetermined, "undetermined"
	}
	return exitcode.Forbidden, "forbidden"
}
