package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"

	"github.com/gin-gonic/gin"
)

// ruleFields are the top-level keys of RuleInput.
var ruleFields = []string{"condition", "name", "symbols"}

// rejectUnknownRuleFields enforces additionalProperties: false of RuleInput for POST rules, which
// the generated decoder does not. Only top-level keys are checked: condition errors and their paths
// stay with the domain parser. A body that is not a JSON object is left to the generated decoder,
// which reports it.
func rejectUnknownRuleFields(c *gin.Context) {
	if c.Request.Method != http.MethodPost || c.FullPath() != "/users/:user_id/rules" {
		c.Next()
		return
	}
	body, err := io.ReadAll(c.Request.Body)
	if err != nil {
		requestError(c, err)
		return
	}
	c.Request.Body = io.NopCloser(bytes.NewReader(body))
	var fields map[string]json.RawMessage
	if json.Unmarshal(body, &fields) == nil {
		var unknown []string
		for k := range fields {
			if !slices.Contains(ruleFields, k) {
				unknown = append(unknown, k)
			}
		}
		if len(unknown) > 0 {
			slices.Sort(unknown)
			abort(c, http.StatusBadRequest, fmt.Sprintf("unknown field %q", unknown[0]))
			return
		}
	}
	c.Next()
}
