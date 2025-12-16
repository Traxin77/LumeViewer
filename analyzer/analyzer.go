package analyzer

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"LumeViewer/custody"

	"golang.org/x/crypto/scrypt"
)

const (
	scryptN      = 1 << 15 // 32768
	scryptR      = 8
	scryptP      = 1
	scryptKeyLen = 32
	saltLen      = 32
	nonceLen     = 12
)

// FileEntry represents metadata for a single file in the manifest
type FileEntry struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	MTime  string `json:"mtime"`
}

// KDFParams stores key derivation function parameters
type KDFParams struct {
	Name    string `json:"name"`
	N       int    `json:"N"`
	R       int    `json:"r"`
	P       int    `json:"p"`
	SaltHex string `json:"salt_hex"`
}

// Manifest represents the evidence bundle manifest
type Manifest struct {
	CaseName     string      `json:"case_name"`
	CaseID       string      `json:"case_id"`
	Investigator string      `json:"investigator"`
	CreatedUTC   string      `json:"created_utc"`
	SystemLocal  string      `json:"system_local"`
	KDF          KDFParams   `json:"kdf"`
	Files        []FileEntry `json:"files"`
}

// VerificationResult holds the results of evidence verification
type VerificationResult struct {
	Success            bool
	BundleHashVerified bool
	ManifestDecrypted  bool
	AllFilesVerified   bool
	FailedFiles        []string
	ExtractedPath      string
	Manifest           *Manifest
	Errors             []string
}

// AnalyzeBundle decrypts, verifies, and extracts an evidence bundle
//
// - encBundlePath: path to the encrypted bundle (.tar.enc)
// - plainHashPath: path to the plaintext hash file (.plain.sha256)
// - password: decryption password
func AnalyzeBundle(encBundlePath, plainHashPath, password, outputDir string) (*VerificationResult, error) {
	result := &VerificationResult{
		Success:     false,
		FailedFiles: []string{},
		Errors:      []string{},
	}

	fmt.Println("\n=== Evidence Bundle Analysis ===")
	fmt.Printf("Bundle: %s\n", encBundlePath)
	fmt.Println()

	// Step 1: Decrypt the bundle
	fmt.Println("[1/7] Decrypting evidence bundle...")
	workDir, err := os.MkdirTemp("", "lume-analyze-*")
	if err != nil {
		return result, fmt.Errorf("failed to create work directory: %w", err)
	}
	defer os.RemoveAll(workDir)

	decryptedTarPath := filepath.Join(workDir, "bundle.tar.gz")
	err = decryptBundle(encBundlePath, decryptedTarPath, password)
	if err != nil {
		result.Errors = append(result.Errors, fmt.Sprintf("Decryption failed: %v", err))
		return result, fmt.Errorf("failed to decrypt bundle: %w", err)
	}
	fmt.Println("✓ Bundle decrypted successfully")

	// Step 2: Verify bundle hash
	fmt.Println("\n[2/7] Verifying bundle integrity...")
	bundleHash, err := computeFileHash(decryptedTarPath)
	if err != nil {
		result.Errors = append(result.Errors, fmt.Sprintf("Hash computation failed: %v", err))
		return result, fmt.Errorf("failed to compute bundle hash: %w", err)
	}

	expectedHash, err := readHashFile(plainHashPath)
	if err != nil {
		result.Errors = append(result.Errors, fmt.Sprintf("Failed to read hash file: %v", err))
		return result, fmt.Errorf("failed to read expected hash: %w", err)
	}

	if bundleHash != expectedHash {
		result.Errors = append(result.Errors, "Bundle hash mismatch - bundle may be tampered!")
		return result, fmt.Errorf("bundle integrity check FAILED: hash mismatch")
	}

	result.BundleHashVerified = true
	fmt.Printf("✓ Bundle integrity verified (SHA256: %s)\n", bundleHash[:16]+"...")

	// Step 3: Extract the bundle
	fmt.Println("\n[3/7] Extracting bundle contents...")
	extractDir := filepath.Join(workDir, "extracted")
	if err := os.MkdirAll(extractDir, 0755); err != nil {
		return result, fmt.Errorf("failed to create extract directory: %w", err)
	}

	manifestEncPath, manifestKeyPath, err := extractTarBundle(decryptedTarPath, extractDir)
	if err != nil {
		result.Errors = append(result.Errors, fmt.Sprintf("Extraction failed: %v", err))
		return result, fmt.Errorf("failed to extract bundle: %w", err)
	}
	fmt.Println("✓ Bundle extracted successfully")

	// Step 4: Decrypt manifest (READ-ONLY - no modifications)
	fmt.Println("\n[4/7] Decrypting manifest...")
	manifest, err := decryptManifest(manifestEncPath, manifestKeyPath)
	if err != nil {
		result.Errors = append(result.Errors, fmt.Sprintf("Manifest decryption failed: %v", err))
		return result, fmt.Errorf("failed to decrypt manifest: %w", err)
	}

	result.ManifestDecrypted = true
	result.Manifest = manifest

	fmt.Printf("✓ Manifest decrypted\n")
	fmt.Printf("  Case: %s | ID: %s | Investigator: %s\n",
		manifest.CaseName, manifest.CaseID, manifest.Investigator)

	// Step 5: Verify all file hashes
	fmt.Println("\n[5/7] Verifying file integrity...")
	verifiedCount := 0
	resultsPath := filepath.Join(extractDir, "results")

	for _, fileEntry := range manifest.Files {
		filePath := filepath.Join(extractDir, fileEntry.Path)

		fileHash, err := computeFileHash(filePath)
		if err != nil {
			result.FailedFiles = append(result.FailedFiles,
				fmt.Sprintf("%s (error: %v)", fileEntry.Path, err))
			continue
		}

		if fileHash != fileEntry.SHA256 {
			result.FailedFiles = append(result.FailedFiles,
				fmt.Sprintf("%s (hash mismatch)", fileEntry.Path))
		} else {
			verifiedCount++
		}
	}

	result.AllFilesVerified = len(result.FailedFiles) == 0

	if result.AllFilesVerified {
		fmt.Printf("✓ All %d files verified successfully\n", verifiedCount)
	} else {
		fmt.Printf("⚠ %d/%d files verified (%d FAILED)\n",
			verifiedCount, len(manifest.Files), len(result.FailedFiles))
		for _, failed := range result.FailedFiles {
			fmt.Printf("  ✗ %s\n", failed)
		}
		result.Errors = append(result.Errors, "Some files failed integrity check")
	}

	// Step 6: Move to final output directory (preserve original manifest)
	fmt.Println("\n[6/7] Finalizing extraction...")

	// If caller did not supply an outputDir, use static public/analyzed
	if outputDir == "" {
		outputDir = filepath.Join("public", "analyzed")
	}

	// Create only public/analyzed (safe — won't recreate /public if it already exists)
	if err := os.MkdirAll(outputDir, 0755); err != nil {
		return result, fmt.Errorf("failed to ensure output directory exists: %w", err)
	}

	// Move results to output directory
	finalResultsPath := filepath.Join(outputDir, "results")
	if err := os.Rename(resultsPath, finalResultsPath); err != nil {
		return result, fmt.Errorf("failed to move results: %w", err)
	}

	// Copy original manifest (decrypted, unmodified) for reference
	originalManifestPath := filepath.Join(outputDir, "MANIFEST.json")
	manifestJSON, _ := json.MarshalIndent(manifest, "", "  ")
	if err := os.WriteFile(originalManifestPath, manifestJSON, 0644); err != nil {
		return result, fmt.Errorf("failed to write manifest: %w", err)
	}

	// Create verification report (separate from manifest)
	now := time.Now()
	verificationReport := map[string]interface{}{
		"verification_timestamp": now.UTC().Format("2006-01-02 15:04:05 MST"),
		"bundle_hash_verified":   result.BundleHashVerified,
		"all_files_verified":     result.AllFilesVerified,
		"total_files":            len(manifest.Files),
		"verified_files":         verifiedCount,
		"failed_files":           len(result.FailedFiles),
		"failed_file_list":       result.FailedFiles,
	}

	reportJSON, _ := json.MarshalIndent(verificationReport, "", "  ")
	reportPath := filepath.Join(outputDir, "VERIFICATION_REPORT.json")
	if err := os.WriteFile(reportPath, reportJSON, 0644); err != nil {
		return result, fmt.Errorf("failed to write verification report: %w", err)
	}

	result.ExtractedPath = outputDir

	// Step 7: Record chain of custody (AUTOMATIC)
	custodyChainPath := strings.TrimSuffix(encBundlePath, ".tar.enc") + ".custody.json"

	// Use the bundle hash (bundleHash) when recording custody
	if err := recordCustodyAccess(custodyChainPath, manifest, bundleHash, password, verifiedCount, len(result.FailedFiles), outputDir, result.BundleHashVerified); err != nil {
		// Non-fatal: warn but continue
		fmt.Printf("\n⚠️  Warning: Failed to record custody: %v\n", err)
	}

	result.Success = result.BundleHashVerified && result.ManifestDecrypted && result.AllFilesVerified

	// Final summary
	fmt.Println("\n=== Verification Complete ===")
	if result.Success {
		fmt.Println("✓ ALL CHECKS PASSED - Evidence integrity verified")
	} else {
		fmt.Println("⚠ VERIFICATION FAILED - See errors above")
	}
	fmt.Printf("\nExtracted to: %s\n", outputDir)
	fmt.Printf("Original manifest: %s\n", originalManifestPath)
	fmt.Printf("Verification report: %s\n", reportPath)

	return result, nil
}

// decryptBundle decrypts an encrypted tar bundle
// File format: [32 bytes salt][12 bytes nonce][encrypted data]
func decryptBundle(encPath, outPath, password string) error {
	// Read encrypted file
	encData, err := os.ReadFile(encPath)
	if err != nil {
		return err
	}

	// Verify minimum file size (salt + nonce)
	minSize := saltLen + nonceLen
	if len(encData) < minSize {
		return fmt.Errorf("encrypted file too short (expected at least %d bytes, got %d)", minSize, len(encData))
	}

	// Extract salt (first 32 bytes)
	salt := encData[:saltLen]

	// Extract nonce (next 12 bytes)
	nonce := encData[saltLen : saltLen+nonceLen]

	// Extract ciphertext (remaining bytes)
	ciphertext := encData[saltLen+nonceLen:]

	// Derive key from password using scrypt
	key, err := scrypt.Key([]byte(password), salt, scryptN, scryptR, scryptP, scryptKeyLen)
	if err != nil {
		return err
	}

	// Decrypt using AES-256-GCM
	block, err := aes.NewCipher(key)
	if err != nil {
		return err
	}

	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return err
	}

	plaintext, err := gcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return fmt.Errorf("decryption failed - wrong password or corrupted data: %w", err)
	}

	// Write decrypted tar to output
	return os.WriteFile(outPath, plaintext, 0600)
}

// extractTarBundle extracts a tar.gz bundle and returns paths to manifest files
func extractTarBundle(tarPath, extractDir string) (manifestEncPath, manifestKeyPath string, err error) {
	file, err := os.Open(tarPath)
	if err != nil {
		return "", "", err
	}
	defer file.Close()

	gzr, err := gzip.NewReader(file)
	if err != nil {
		return "", "", err
	}
	defer gzr.Close()

	tr := tar.NewReader(gzr)

	for {
		header, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", "", err
		}

		target := filepath.Join(extractDir, header.Name)

		switch header.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0755); err != nil {
				return "", "", err
			}
		case tar.TypeReg:
			// Create parent directory
			if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
				return "", "", err
			}

			// Extract file
			outFile, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(header.Mode))
			if err != nil {
				return "", "", err
			}

			if _, err := io.Copy(outFile, tr); err != nil {
				outFile.Close()
				return "", "", err
			}
			outFile.Close()

			// Track manifest files
			if header.Name == "MANIFEST.json.enc" {
				manifestEncPath = target
			} else if header.Name == "MANIFEST.key.info" {
				manifestKeyPath = target
			}
		}
	}

	if manifestEncPath == "" || manifestKeyPath == "" {
		return "", "", fmt.Errorf("manifest files not found in bundle")
	}

	return manifestEncPath, manifestKeyPath, nil
}

// decryptManifest decrypts the manifest (READ-ONLY - no modifications)
func decryptManifest(manifestEncPath, manifestKeyPath string) (*Manifest, error) {
	// Read encrypted manifest
	encData, err := os.ReadFile(manifestEncPath)
	if err != nil {
		return nil, err
	}

	// Read key info
	keyData, err := os.ReadFile(manifestKeyPath)
	if err != nil {
		return nil, err
	}

	var keyInfo map[string]string
	if err := json.Unmarshal(keyData, &keyInfo); err != nil {
		return nil, err
	}

	// Get AES key
	aesKeyHex := keyInfo["key_hex"]
	aesKey, err := hex.DecodeString(aesKeyHex)
	if err != nil {
		return nil, err
	}

	// Extract nonce and ciphertext
	if len(encData) < 12 {
		return nil, fmt.Errorf("encrypted manifest too short")
	}

	nonce := encData[:12]
	ciphertext := encData[12:]

	// Decrypt
	block, err := aes.NewCipher(aesKey)
	if err != nil {
		return nil, err
	}

	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}

	plaintext, err := gcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return nil, fmt.Errorf("manifest decryption failed: %w", err)
	}

	// Parse manifest (no modifications - forensically sound)
	var manifest Manifest
	if err := json.Unmarshal(plaintext, &manifest); err != nil {
		return nil, err
	}

	return &manifest, nil
}

// readHashFile reads a hash from a .sha256 file
func readHashFile(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}

	hash := strings.TrimSpace(string(data))
	// Remove any filename if present (some formats include it)
	if idx := strings.Index(hash, " "); idx != -1 {
		hash = hash[:idx]
	}

	return hash, nil
}

// computeFileHash computes SHA-256 hash of a file
func computeFileHash(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()

	hasher := sha256.New()
	if _, err := io.Copy(hasher, bufio.NewReader(file)); err != nil {
		return "", err
	}

	return hex.EncodeToString(hasher.Sum(nil)), nil
}

// recordCustodyAccess automatically records chain of custody access
func recordCustodyAccess(custodyChainPath string, manifest *Manifest, bundleHash, password string, verifiedCount, failedCount int, outputDir string, bundleHashMatch bool) error {
	fmt.Println("\n[7/7] Recording chain of custody...")

	// Load existing chain (if exists)
	existingChain, err := custody.LoadCustodyChain(custodyChainPath)
	if err != nil {
		return fmt.Errorf("failed to load custody chain: %w", err)
	}

	// Verify existing chain if present
	if existingChain != nil {
		fmt.Println("\nExisting custody chain found.")
		fmt.Println("Verifying chain integrity...")
		
		valid, errors, err := custody.VerifyCustodyChain(existingChain, password)
		if err != nil {
			return fmt.Errorf("failed to verify custody chain: %w", err)
		}
		
		if !valid {
			fmt.Println("\n❌ CUSTODY CHAIN VERIFICATION FAILED")
			fmt.Println("\nIssues detected:")
			for _, errMsg := range errors {
				fmt.Printf("  ✗ %s\n", errMsg)
			}
			fmt.Println("\n⚠️  WARNING: Evidence custody chain has been tampered with!")
			fmt.Println("This indicates the access log has been modified after creation.")
			fmt.Println("The evidence integrity may be compromised.")
			
			reader := bufio.NewReader(os.Stdin)
			fmt.Print("\nDo you want to continue recording custody? (yes/no): ")
			response, _ := reader.ReadString('\n')
			response = strings.ToLower(strings.TrimSpace(response))
			
			if response != "yes" {
				return fmt.Errorf("custody recording cancelled due to chain tampering")
			}
		} else {
			fmt.Println("✅ Chain integrity verified")
			
			// Display previous entries
			if len(existingChain.Entries) > 0 {
				fmt.Println("\nPrevious Access:")
				lastEntry := existingChain.Entries[len(existingChain.Entries)-1]
				fmt.Printf("  Entry #%d: %s (%s)\n", lastEntry.Seq, lastEntry.Analyst.Name, lastEntry.Analyst.BadgeID)
				fmt.Printf("  Date: %s\n", lastEntry.Timestamp)
				fmt.Printf("  Machine: %s\n", lastEntry.System.ComputerName)
				fmt.Printf("  Status: ✅ Verified\n")
			}
		}
	}

	// Prompt for analyst information
	fmt.Println("\n━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")
	fmt.Println("📋 CHAIN OF CUSTODY - Access Record")
	fmt.Println("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")

	if existingChain == nil {
		fmt.Println("\nNo custody chain found. Creating new chain...")
	}

	fmt.Println("\nPlease provide your information:")

	analystInfo, err := custody.PromptAnalystInfo()
	if err != nil {
		return fmt.Errorf("failed to get analyst information: %w", err)
	}

	// Collect system information automatically
	fmt.Println("\nCollecting system information...")
	systemInfo, err := custody.CollectSystemInfo()
	if err != nil {
		return fmt.Errorf("failed to collect system information: %w", err)
	}

	fmt.Printf("✅ Computer: %s\n", systemInfo.ComputerName)
	fmt.Printf("✅ Username: %s\n", systemInfo.Username)
	fmt.Printf("✅ IP Address: %s\n", systemInfo.IPAddress)

	// Prepare verification info
	verificationInfo := custody.VerificationInfo{
		BundleHashMatch: bundleHashMatch,
		FilesVerified:   verifiedCount,
		FilesFailed:     failedCount,
		OutputDirectory: outputDir,
	}

	// Create or update custody chain
	if existingChain == nil {
		// Create new chain
		fmt.Println("\nCreating custody entry...")
		
		chain, err := custody.CreateCustodyChain(
			manifest.CaseID,
			manifest.CaseName,
			bundleHash,
			manifest.Investigator,
			manifest.CreatedUTC,
			analystInfo,
			systemInfo,
			verificationInfo,
			password,
		)
		if err != nil {
			return fmt.Errorf("failed to create custody chain: %w", err)
		}
		
		// Save chain
		if err := custody.SaveCustodyChain(chain, custodyChainPath); err != nil {
			return fmt.Errorf("failed to save custody chain: %w", err)
		}
		
		fmt.Printf("✅ Entry #1: ACCESSED\n")
		fmt.Printf("   Analyst: %s (%s)\n", analystInfo.Name, analystInfo.BadgeID)
		fmt.Printf("   Machine: %s\n", systemInfo.ComputerName)
		fmt.Printf("   Signed: YES\n")
		fmt.Printf("\n✅ Custody chain created: %s\n", custodyChainPath)
		
	} else {
		// Add entry to existing chain
		
		// Check if different machine/user
		lastEntry := existingChain.Entries[len(existingChain.Entries)-1]
		if systemInfo.ComputerName != lastEntry.System.ComputerName || 
		   systemInfo.Username != lastEntry.System.Username {
			fmt.Println("\n⚠️  NOTICE: Different machine/user detected")
			fmt.Printf("   Previous: %s @ %s\n", lastEntry.Analyst.Name, lastEntry.System.ComputerName)
			fmt.Printf("   Current:  %s @ %s\n", analystInfo.Name, systemInfo.ComputerName)
		}
		
		fmt.Println("\nAdding custody entry...")
		
		err := custody.AddCustodyEntry(
			existingChain,
			analystInfo,
			systemInfo,
			verificationInfo,
			password,
		)
		if err != nil {
			return fmt.Errorf("failed to add custody entry: %w", err)
		}
		
		// Save updated chain
		if err := custody.SaveCustodyChain(existingChain, custodyChainPath); err != nil {
			return fmt.Errorf("failed to save custody chain: %w", err)
		}
		
		newEntry := existingChain.Entries[len(existingChain.Entries)-1]
		fmt.Printf("✅ Entry #%d: ACCESSED\n", newEntry.Seq)
		fmt.Printf("   Analyst: %s (%s)\n", analystInfo.Name, analystInfo.BadgeID)
		fmt.Printf("   Machine: %s\n", systemInfo.ComputerName)
		fmt.Printf("   Previous: %s (%s)\n", lastEntry.Analyst.Name, lastEntry.Analyst.BadgeID)
		fmt.Printf("   Signed: YES\n")
		fmt.Printf("\n✅ Custody chain updated\n")
	}

	fmt.Println("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")
	fmt.Println("⚠️  IMPORTANT: Keep custody chain file with the bundle")
	fmt.Println("   This file records all evidence access and is tamper-proof.")
	fmt.Printf("   Location: %s\n", custodyChainPath)

	return nil
}