package cli

import (
	"fmt"
	"os"

	"github.com/LeeYudok/dok3orchestrator/internal/dispatch"
)

// runPromptTemplateCmd 는 위임 프롬프트 빈 틀을 출력한다(#98). prompt-template task|review|investigate
func runPromptTemplateCmd(rest []string) error {
	if len(rest) != 1 {
		return fmt.Errorf("usage: prompt-template task|review|investigate")
	}
	tpl, err := dispatch.PromptTemplate(rest[0])
	if err != nil {
		return err
	}
	_, err = os.Stdout.WriteString(tpl)
	return err
}
