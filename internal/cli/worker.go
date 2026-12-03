package cli

import (
	"github.com/spf13/cobra"

	"github.com/AlexeyKurlevsky/voice_assistant/internal/application"
)

// newWorkerCmd — отдельный фоновый процесс: берёт задачи из БД и обрабатывает.
// Пользовательские команды (load и т.д.) обработку не запускают.
func newWorkerCmd(w *application.Worker) *cobra.Command {
	return &cobra.Command{
		Use:   "worker",
		Short: "Запустить фоновый воркер обработки задач",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return w.Run(cmd.Context())
		},
	}
}
