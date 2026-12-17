package tui

import "github.com/charmbracelet/lipgloss"

var (
	colorPrimary   = lipgloss.AdaptiveColor{Light: "#5A32A3", Dark: "#A78BFA"}
	colorAccent    = lipgloss.AdaptiveColor{Light: "#0369A1", Dark: "#38BDF8"}
	colorMuted     = lipgloss.AdaptiveColor{Light: "#6B7280", Dark: "#9CA3AF"}
	colorBorder    = lipgloss.AdaptiveColor{Light: "#D1D5DB", Dark: "#374151"}
	colorBorderAct = lipgloss.AdaptiveColor{Light: "#5A32A3", Dark: "#A78BFA"}
	colorGreen     = lipgloss.AdaptiveColor{Light: "#15803D", Dark: "#4ADE80"}
	colorAmber     = lipgloss.AdaptiveColor{Light: "#B45309", Dark: "#FBBF24"}
	colorRed       = lipgloss.AdaptiveColor{Light: "#B91C1C", Dark: "#F87171"}

	headerBarStyle = lipgloss.NewStyle().
			Bold(true).
			Padding(0, 1).
			BorderBottom(true).
			BorderStyle(lipgloss.NormalBorder()).
			BorderForeground(colorBorder)

	badgeStyle = lipgloss.NewStyle().
			Bold(true).
			Padding(0, 1).
			Foreground(lipgloss.Color("#111827")).
			Background(colorPrimary)

	quotaOKStyle = lipgloss.NewStyle().
			Foreground(colorGreen).
			Padding(0, 1)

	quotaWarnStyle = lipgloss.NewStyle().
			Foreground(colorAmber).
			Padding(0, 1)

	quotaCritStyle = lipgloss.NewStyle().
			Foreground(colorRed).
			Bold(true).
			Padding(0, 1)

	paneStyle = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(colorBorder).
			Padding(0, 1)

	paneFocusedStyle = lipgloss.NewStyle().
				Border(lipgloss.RoundedBorder()).
				BorderForeground(colorBorderAct).
				Padding(0, 1)

	tabActiveStyle = lipgloss.NewStyle().
			Bold(true).
			Foreground(colorPrimary).
			Underline(true).
			Padding(0, 1)

	tabInactiveStyle = lipgloss.NewStyle().
				Foreground(colorMuted).
				Padding(0, 1)

	selectedRowStyle = lipgloss.NewStyle().
				Bold(true).
				Foreground(colorAccent)

	mutedStyle = lipgloss.NewStyle().Foreground(colorMuted)
	userStyle  = lipgloss.NewStyle().Bold(true).Foreground(colorAccent)
	orchStyle  = lipgloss.NewStyle().Bold(true).Foreground(colorPrimary)
	toolStyle  = lipgloss.NewStyle().Foreground(colorAmber)
	errStyle   = lipgloss.NewStyle().Foreground(colorRed).Bold(true)
	okStyle    = lipgloss.NewStyle().Foreground(colorGreen)

	modalStyle = lipgloss.NewStyle().
			Border(lipgloss.DoubleBorder()).
			BorderForeground(colorPrimary).
			Padding(1, 2)

	footerStyle = lipgloss.NewStyle().
			Foreground(colorMuted).
			Padding(0, 1)
)
