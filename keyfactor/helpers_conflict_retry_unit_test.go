package keyfactor

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func conflictResponse(status int, retryAfter, body string) *http.Response {
	resp := &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
	if retryAfter != "" {
		resp.Header.Set("Retry-After", retryAfter)
	}
	return resp
}

// check409 only claims an HTTP 409; every other status, and a missing response,
// is left to the caller's existing handling.
func TestUnitCheck409(t *testing.T) {
	t.Run("409 with Command's error document", func(t *testing.T) {
		is409, delay, err := check409(conflictResponse(http.StatusConflict, "", lockConflictBody), "PUT")
		require.True(t, is409)
		assert.Zero(t, delay, "no Retry-After: the loop's own backoff applies")
		require.Error(t, err)
		assert.Equal(t, "server returned 409 Conflict on PUT: "+lockConflictMessage+" (ErrorCode "+lockConflictErrorCode+")", err.Error())
	})

	t.Run("409 honours Retry-After", func(t *testing.T) {
		is409, delay, err := check409(conflictResponse(http.StatusConflict, "3", lockConflictBody), "PUT")
		require.True(t, is409)
		assert.Equal(t, 3*time.Second, delay)
		assert.Error(t, err)
	})

	t.Run("409 with an empty body", func(t *testing.T) {
		is409, _, err := check409(conflictResponse(http.StatusConflict, "", ""), "PUT")
		require.True(t, is409)
		assert.Equal(t, "server returned 409 Conflict on PUT", err.Error())
	})

	for _, status := range []int{http.StatusOK, http.StatusBadRequest, http.StatusNotFound, http.StatusTooManyRequests, http.StatusInternalServerError} {
		status := status
		t.Run(http.StatusText(status)+" is not claimed", func(t *testing.T) {
			is409, delay, err := check409(conflictResponse(status, "3", lockConflictBody), "PUT")
			assert.False(t, is409)
			assert.Zero(t, delay)
			assert.NoError(t, err)
		})
	}

	t.Run("nil response", func(t *testing.T) {
		is409, delay, err := check409(nil, "PUT")
		assert.False(t, is409)
		assert.Zero(t, delay)
		assert.NoError(t, err)
	})
}

func TestUnitCommandErrorDetail(t *testing.T) {
	cases := []struct{ name, body, want string }{
		{"message and code", `{"ErrorCode":"0xA0060000","Message":" locked "}`, "locked (ErrorCode 0xA0060000)"},
		{"message only", `{"Message":"locked"}`, "locked"},
		{"empty", "  \n", ""},
		{"not json is returned as is", "Bad Gateway", "Bad Gateway"},
		{"json without a message is returned as is", `{"x":1}`, `{"x":1}`},
		{"long body is cut", strings.Repeat("a", 600), strings.Repeat("a", 512) + "..."},
	}
	for _, c := range cases {
		c := c
		t.Run(c.name, func(t *testing.T) {
			assert.Equal(t, c.want, commandErrorDetail(c.body))
		})
	}
}
