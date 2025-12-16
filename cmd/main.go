package main

import (
	"bufio"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"LumeViewer/analyzer"
	"LumeViewer/custody"
)

func main() {
	// Define subcommands
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}

	command := os.Args[1]

	switch command {
	case "analyze":
		runAnalyze(os.Args[2:])
	case "verify-custody":
		runVerifyCustody(os.Args[2:])
	case "help", "--help", "-h":
		printUsage()
	default:
		fmt.Printf("Unknown command: %s\n\n", command)
		printUsage()
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Println("═══════════════════════════════════════════")
	fmt.Println("  Lume Evidence Bundle Analyzer")
	fmt.Println("═══════════════════════════════════════════")
	fmt.Println("\nUsage:")
	fmt.Println("  lume <command> [options]")
	fmt.Println("\nCommands:")
	fmt.Println("  analyze           Analyze and extract evidence bundle")
	fmt.Println("  verify-custody    Verify chain of custody integrity")
	fmt.Println("  help              Show this help message")
	fmt.Println("\nExamples:")
	fmt.Println("  lume analyze --bundle evidence.tar.enc")
	fmt.Println("  lume verify-custody --chain evidence.custody.json --password <pass>")
	fmt.Println("\nFor command-specific help:")
	fmt.Println("  lume analyze --help")
	fmt.Println("  lume verify-custody --help")
}

func runAnalyze(args []string) {
	// Define flags for analyze command
	analyzeFlags := flag.NewFlagSet("analyze", flag.ExitOnError)
	bundlePath := analyzeFlags.String("bundle", "", "Path to encrypted bundle (.tar.enc)")
	hashPath := analyzeFlags.String("hash", "", "Path to plaintext hash file (.plain.sha256)")
	outputDir := analyzeFlags.String("output", "", "Output directory (default: analyzed_<timestamp>)")

	analyzeFlags.Parse(args)

	fmt.Println("\n═══════════════════════════════════════════")
	fmt.Println("  Lume Evidence Bundle Analyzer")
	fmt.Println("═══════════════════════════════════════════")

	reader := bufio.NewReader(os.Stdin)
	var bundle, hash, password, output string

	// Get bundle path
	if *bundlePath != "" {
		bundle = *bundlePath
	} else {
		fmt.Print("\nEncrypted Bundle Path (.tar.enc): ")
		bundle, _ = reader.ReadString('\n')
		bundle = strings.TrimSpace(bundle)
	}

	// Validate bundle exists
	if bundle == "" {
		fmt.Println("\n❌ Error: Bundle path is required")
		os.Exit(1)
	}

	if _, err := os.Stat(bundle); os.IsNotExist(err) {
		fmt.Printf("\n❌ Error: Bundle file not found: %s\n", bundle)
		os.Exit(1)
	}

	// Get hash path (auto-detect if not provided)
	if *hashPath != "" {
		hash = *hashPath
	} else {
		hash = strings.TrimSuffix(bundle, ".tar.enc") + ".plain.sha256"
		if _, err := os.Stat(hash); os.IsNotExist(err) {
			fmt.Print("\nPlaintext Hash Path (.plain.sha256): ")
			hash, _ = reader.ReadString('\n')
			hash = strings.TrimSpace(hash)
		} else {
			fmt.Printf("\nAuto-detected hash file: %s\n", hash)
		}
	}

	// Validate hash file exists
	if _, err := os.Stat(hash); os.IsNotExist(err) {
		fmt.Printf("\n❌ Error: Hash file not found: %s\n", hash)
		os.Exit(1)
	}

	// ALWAYS prompt for password (never as flag - security best practice)
	fmt.Print("\nDecryption Password: ")
	password, _ = reader.ReadString('\n')
	password = strings.TrimSpace(password)

	if password == "" {
		fmt.Println("\n❌ Error: Password is required")
		os.Exit(1)
	}

	// Get output directory
	if *outputDir != "" {
		output = *outputDir
	} else {
		fmt.Print("Output Directory (press Enter for default): ")
		output, _ = reader.ReadString('\n')
		output = strings.TrimSpace(output)
	}

	fmt.Println()

	// Analyze the bundle (includes automatic custody tracking)
	result, err := analyzer.AnalyzeBundle(bundle, hash, password, output)
	
	if err != nil {
		fmt.Printf("\n❌ Analysis failed: %v\n", err)
		if result != nil && len(result.Errors) > 0 {
			fmt.Println("\nDetailed Errors:")
			for _, e := range result.Errors {
				fmt.Printf("  • %s\n", e)
			}
		}
		os.Exit(1)
	}

	// Print detailed results
	fmt.Println("\n═══════════════════════════════════════════")
	fmt.Println("  VERIFICATION RESULTS")
	fmt.Println("═══════════════════════════════════════════")

	if result.Success {
		fmt.Println("\n✅ STATUS: ALL CHECKS PASSED")
		fmt.Println("\nThe evidence bundle has been successfully verified:")
		fmt.Printf("  ✓ Bundle integrity verified\n")
		fmt.Printf("  ✓ Manifest decrypted\n")
		fmt.Printf("  ✓ All %d files verified\n", len(result.Manifest.Files))
		fmt.Printf("  ✓ Chain of custody recorded\n")
	} else {
		fmt.Println("\n⚠️  STATUS: VERIFICATION ISSUES DETECTED")
		if !result.BundleHashVerified {
			fmt.Println("  ✗ Bundle hash verification FAILED")
		}
		if !result.ManifestDecrypted {
			fmt.Println("  ✗ Manifest decryption FAILED")
		}
		if !result.AllFilesVerified {
			fmt.Printf("  ✗ %d file(s) failed integrity check\n", len(result.FailedFiles))
		}
	}

	// Display case information
	if result.Manifest != nil {
		fmt.Println("\n--- Case Information ---")
		fmt.Printf("  Case Name: %s\n", result.Manifest.CaseName)
		fmt.Printf("  Case ID: %s\n", result.Manifest.CaseID)
		fmt.Printf("  Investigator: %s\n", result.Manifest.Investigator)
		fmt.Printf("  Created: %s\n", result.Manifest.CreatedUTC)
		fmt.Printf("  Total Files: %d\n", len(result.Manifest.Files))
	}

	// Display extracted files location
	fmt.Println("\n--- Output ---")
	fmt.Printf("  Extracted to: %s\n", result.ExtractedPath)
	fmt.Printf("  Original manifest: %s\n", filepath.Join(result.ExtractedPath, "MANIFEST.json"))
	fmt.Printf("  Verification report: %s\n", filepath.Join(result.ExtractedPath, "VERIFICATION_REPORT.json"))
	fmt.Printf("  Evidence files: %s\n", filepath.Join(result.ExtractedPath, "results"))
	
	// Display custody chain location
	custodyChainPath := strings.TrimSuffix(bundle, ".tar.enc") + ".custody.json"
	custodyReportPath := filepath.Join(result.ExtractedPath, "CUSTODY_REPORT.json")
	if _, err := os.Stat(custodyChainPath); err == nil {
		fmt.Printf("  Custody chain: %s\n", custodyChainPath)
		fmt.Printf("  Custody report: %s\n", custodyReportPath)
	}

	// Display failed files if any
	if len(result.FailedFiles) > 0 {
		fmt.Println("\n--- Failed Files ---")
		for _, failed := range result.FailedFiles {
			fmt.Printf("  ✗ %s\n", failed)
		}
	}

	fmt.Println("\n═══════════════════════════════════════════")
	
	if result.Success {
		fmt.Println("✅ Analysis complete - Evidence is ready for review")
		fmt.Println("\nNext steps:")
		fmt.Println("  1. Review extracted files in the output directory")
		fmt.Println("  2. Check VERIFICATION_REPORT.json for details")
		fmt.Println("  3. Check CUSTODY_REPORT.json for custody verification")
		fmt.Println("  4. Original MANIFEST.json preserved (unmodified)")
	} else {
		fmt.Println("⚠️  Analysis complete with errors - Review issues above")
	}

	// Automatically run custody verification
	fmt.Println("\n═══════════════════════════════════════════")
	fmt.Println("  AUTOMATIC CUSTODY VERIFICATION")
	fmt.Println("═══════════════════════════════════════════\n")
	
	if _, err := os.Stat(custodyChainPath); err == nil {
		fmt.Println("Running custody chain verification...")
		
		// Run verification and generate JSON report
		err := custody.VerifyAndGenerateReport(custodyChainPath, password, custodyReportPath)
		if err != nil {
			fmt.Printf("⚠️  Warning: Custody verification failed: %v\n", err)
		} else {
			fmt.Printf("✅ Custody verification complete\n")
			fmt.Printf("   Report saved to: %s\n", custodyReportPath)
		}
	} else {
		fmt.Println("ℹ️  No custody chain found - skipping verification")
	}
}

func runVerifyCustody(args []string) {
	// Define flags for verify-custody command
	custodyFlags := flag.NewFlagSet("verify-custody", flag.ExitOnError)
	chainPath := custodyFlags.String("chain", "", "Path to custody chain file (.custody.json)")
	password := custodyFlags.String("password", "", "Bundle password (optional, for signature verification)")
	outputPath := custodyFlags.String("output", "", "Output path for custody report JSON (default: CUSTODY_REPORT.json)")
	showHelp := custodyFlags.Bool("help", false, "Show help for verify-custody command")

	custodyFlags.Parse(args)

	if *showHelp {
		fmt.Println("\n═══════════════════════════════════════════")
		fmt.Println("  Chain of Custody Verification")
		fmt.Println("═══════════════════════════════════════════")
		fmt.Println("\nUsage:")
		fmt.Println("  lume verify-custody --chain <custody.json> [--password <pass>] [--output <report.json>]")
		fmt.Println("\nOptions:")
		fmt.Println("  --chain      Path to custody chain file (.custody.json)")
		fmt.Println("  --password   Bundle password (optional, for signature verification)")
		fmt.Println("  --output     Output path for custody report (default: CUSTODY_REPORT.json)")
		fmt.Println("\nExamples:")
		fmt.Println("  # Generate custody report without verification")
		fmt.Println("  lume verify-custody --chain evidence.custody.json")
		fmt.Println()
		fmt.Println("  # Generate custody report with verification")
		fmt.Println("  lume verify-custody --chain evidence.custody.json --password mypass123")
		return
	}

	if *chainPath == "" {
		fmt.Println("\n❌ Error: Chain path is required")
		fmt.Println("\nUsage: lume verify-custody --chain <custody.json> [--password <pass>] [--output <report.json>]")
		fmt.Println("Use 'lume verify-custody --help' for more information")
		os.Exit(1)
	}

	// Set default output path
	output := *outputPath
	if output == "" {
		output = "CUSTODY_REPORT.json"
	}

	fmt.Println("\n═══════════════════════════════════════════")
	fmt.Println("  CHAIN OF CUSTODY VERIFICATION")
	fmt.Println("═══════════════════════════════════════════\n")

	// Run verification and generate JSON report
	err := custody.VerifyAndGenerateReport(*chainPath, *password, output)
	if err != nil {
		fmt.Printf("❌ Error: %v\n", err)
		os.Exit(1)
	}

	fmt.Printf("✅ Custody report generated successfully\n")
	fmt.Printf("   Report saved to: %s\n", output)
}