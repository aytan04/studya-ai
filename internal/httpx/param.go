// Package httpx holds what the HTTP handlers of every feature share.
package httpx

import (
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/aytan04/studya/internal/response"
)

// ParamID reads the path parameter name as a row id: a positive integer that
// fits in an int64, in decimal digits only. Anything else ("abc", "0", "-1",
// "+1", "1.5", a number past int64) is 400 "Invalid id": pass it to
// response.Error.
func ParamID(c *gin.Context, name string) (int64, error) {
	// ParseUint takes no sign, and bit size 63 keeps the id within int64.
	id, err := strconv.ParseUint(c.Param(name), 10, 63)
	if err != nil || id == 0 {
		return 0, response.BadRequest("Invalid id")
	}
	return int64(id), nil
}
