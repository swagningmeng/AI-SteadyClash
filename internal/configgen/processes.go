package configgen

// ValidateProcesses checks extra names with the compiler's own rule parser.
func ValidateProcesses(extra []string) error {
	_, err := makeRules(extra)
	return err
}
