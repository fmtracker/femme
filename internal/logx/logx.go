// Package logx writes log lines the way log viewers of femme expect them: "level: (scope) message".
package logx

import (
	"fmt"
	"os"
)

// Info logs one line. An empty scope is left out.
func Info(scope, format string, args ...any) { write("info", scope, format, args) }

// Warn logs one line about something that went wrong but was handled.
func Warn(scope, format string, args ...any) { write("warning", scope, format, args) }

func write(level, scope, format string, args []any) {
	if scope != "" {
		scope = "(" + scope + ") "
	}
	fmt.Fprintf(os.Stderr, "%s: %s%s\n", level, scope, fmt.Sprintf(format, args...))
}
