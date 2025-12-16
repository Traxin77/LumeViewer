package custody

import (
	"bufio"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"golang.org/x/crypto/pbkdf2"
)

const VERSION = "v1.0.0"

// AnalystInfo stores analyst identification information
type AnalystInfo struct {
	Name    string `json:"name"`
	BadgeID string `json:"badge_id"`
	Agency  string `json:"agency"`
	Purpose string `json:"purpose"`
}

// SystemInfo stores system information
type SystemInfo struct {
	Username     string `json:"username"`
	ComputerName string `json:"computer_name"`
	IPAddress    string `json:"ip_address"`
	OS           string `json:"os"`
	HardwareID   string `json:"hardware_id"`
	LumeVersion  string `json:"lume_version"`
}

// VerificationInfo stores verification results
type VerificationInfo struct {
	BundleHashMatch bool   `json:"bundle_hash_match"`
	FilesVerified   int    `json:"files_verified"`
	FilesFailed     int    `json:"files_failed"`
	OutputDirectory string `json:"output_directory"`
}

// CustodyEntry represents a single custody chain entry
type CustodyEntry struct {
	Seq           int              `json:"seq"`
	Action        string           `json:"action"`
	Timestamp     string           `json:"timestamp"`
	Analyst       AnalystInfo      `json:"analyst"`
	System        SystemInfo       `json:"system"`
	Verification  VerificationInfo `json:"verification"`
	PrevEntryHash string           `json:"prev_entry_hash"`
	EntryHash     string           `json:"entry_hash"`
	Signature     string           `json:"signature"`
}

// CustodyChain represents the complete custody chain
type CustodyChain struct {
	CaseID               string         `json:"case_id"`
	CaseName             string         `json:"case_name"`
	BundleHash           string         `json:"bundle_hash"`
	OriginalInvestigator string         `json:"original_investigator"`
	BundleCreated        string         `json:"bundle_created"`
	CustodyStarted       string         `json:"custody_started"`
	Entries              []CustodyEntry `json:"entries"`
}

// CustodyReportEntry represents a custody entry for the report (without hashes/signatures)
type CustodyReportEntry struct {
	EntryNumber  int              `json:"entry_number"`
	Action       string           `json:"action"`
	Timestamp    string           `json:"timestamp"`
	Analyst      AnalystInfo      `json:"analyst"`
	System       SystemInfo       `json:"system"`
	Verification VerificationInfo `json:"verification"`
}

// CustodyReport represents the custody verification report
type CustodyReport struct {
	ReportGenerated      string               `json:"report_generated"`
	CaseID               string               `json:"case_id"`
	CaseName             string               `json:"case_name"`
	OriginalInvestigator string               `json:"original_investigator"`
	BundleCreated        string               `json:"bundle_created"`
	CustodyStarted       string               `json:"custody_started"`
	TotalEntries         int                  `json:"total_entries"`
	Verified             bool                 `json:"verified"`
	ChainStatus          string               `json:"chain_status"`
	Issues               []string             `json:"issues,omitempty"`
	Entries              []CustodyReportEntry `json:"entries"`
}

// PromptAnalystInfo prompts the user for analyst information
func PromptAnalystInfo() (AnalystInfo, error) {
	reader := bufio.NewReader(os.Stdin)
	var info AnalystInfo

	fmt.Print("Your Name: ")
	name, err := reader.ReadString('\n')
	if err != nil {
		return info, err
	}
	info.Name = strings.TrimSpace(name)

	fmt.Print("Badge/Employee ID: ")
	badge, err := reader.ReadString('\n')
	if err != nil {
		return info, err
	}
	info.BadgeID = strings.TrimSpace(badge)

	fmt.Print("Agency/Department: ")
	agency, err := reader.ReadString('\n')
	if err != nil {
		return info, err
	}
	info.Agency = strings.TrimSpace(agency)

	fmt.Print("Purpose of Access: ")
	purpose, err := reader.ReadString('\n')
	if err != nil {
		return info, err
	}
	info.Purpose = strings.TrimSpace(purpose)

	// Validate all fields are non-empty
	if info.Name == "" || info.BadgeID == "" || info.Agency == "" || info.Purpose == "" {
		return info, fmt.Errorf("all fields are required")
	}

	return info, nil
}

// CollectSystemInfo automatically collects system information
func CollectSystemInfo() (SystemInfo, error) {
	var info SystemInfo

	// Get username
	if homeDir, err := os.UserHomeDir(); err == nil {
		parts := strings.Split(homeDir, string(os.PathSeparator))
		if len(parts) > 0 {
			info.Username = parts[len(parts)-1]
		}
	}
	if info.Username == "" {
		info.Username = os.Getenv("USER")
		if info.Username == "" {
			info.Username = os.Getenv("USERNAME")
		}
	}

	// Get computer name
	hostname, err := os.Hostname()
	if err != nil {
		return info, err
	}
	info.ComputerName = hostname

	// Get IP address
	info.IPAddress = getIPAddress()

	// Get OS
	info.OS = fmt.Sprintf("%s %s", runtime.GOOS, runtime.GOARCH)

	// Get hardware ID
	info.HardwareID = GetHardwareID()

	// Set version
	info.LumeVersion = VERSION

	return info, nil
}

// getIPAddress gets the best available IPv4 address
func getIPAddress() string {
	interfaces, err := net.Interfaces()
	if err != nil {
		return "unknown"
	}

	var candidates []string

	for _, iface := range interfaces {
		// Skip down interfaces
		if iface.Flags&net.FlagUp == 0 {
			continue
		}

		// Skip loopback
		if iface.Flags&net.FlagLoopback != 0 {
			continue
		}

		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}

		for _, addr := range addrs {
			ipnet, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}

			ip := ipnet.IP.To4()
			if ip == nil {
				continue // Skip IPv6
			}

			ipStr := ip.String()

			// Prioritize non-link-local addresses
			if !isLinkLocal(ip) {
				// Prefer non-private IPs, but accept private
				if !ip.IsPrivate() {
					return ipStr // Public IP - best choice
				}
				// Private but routable (192.168.x.x, 10.x.x.x, 172.16-31.x.x)
				candidates = append([]string{ipStr}, candidates...) // Prepend
			} else {
				// Link-local (169.254.x.x) - lowest priority
				candidates = append(candidates, ipStr)
			}
		}
	}

	if len(candidates) > 0 {
		return candidates[0]
	}

	return "unknown"
}

// isLinkLocal checks if an IP is a link-local address (169.254.x.x)
func isLinkLocal(ip net.IP) bool {
	return ip[0] == 169 && ip[1] == 254
}

// GetHardwareID generates a hardware-based identifier
func GetHardwareID() string {
	var parts []string

	// Get CPU ID (best effort)
	cpuID := getCPUID()
	if cpuID != "" {
		parts = append(parts, cpuID)
	}

	// Get MAC address
	macAddr := getMACAddress()
	if macAddr != "" {
		parts = append(parts, macAddr)
	}

	// Get hostname
	hostname, _ := os.Hostname()
	parts = append(parts, hostname)

	// If we got some identifiers, hash them
	if len(parts) > 0 {
		combined := strings.Join(parts, "|")
		hash := sha256.Sum256([]byte(combined))
		return hex.EncodeToString(hash[:])
	}

	// Fallback: hostname + UUID
	uuid := make([]byte, 16)
	rand.Read(uuid)
	fallback := fmt.Sprintf("%s|%s", hostname, hex.EncodeToString(uuid))
	hash := sha256.Sum256([]byte(fallback))
	return hex.EncodeToString(hash[:])
}

// getCPUID attempts to get CPU identifier
func getCPUID() string {
	if runtime.GOOS == "linux" {
		data, err := os.ReadFile("/proc/cpuinfo")
		if err == nil {
			lines := strings.Split(string(data), "\n")
			for _, line := range lines {
				if strings.Contains(line, "Serial") || strings.Contains(line, "processor") {
					parts := strings.Split(line, ":")
					if len(parts) > 1 {
						return strings.TrimSpace(parts[1])
					}
				}
			}
		}
	} else if runtime.GOOS == "windows" {
		out, err := exec.Command("wmic", "cpu", "get", "ProcessorId").Output()
		if err == nil {
			lines := strings.Split(string(out), "\n")
			if len(lines) > 1 {
				return strings.TrimSpace(lines[1])
			}
		}
	}
	return ""
}

// getMACAddress gets the first non-loopback MAC address
func getMACAddress() string {
	interfaces, err := net.Interfaces()
	if err != nil {
		return ""
	}

	for _, iface := range interfaces {
		if iface.Flags&net.FlagLoopback == 0 && iface.Flags&net.FlagUp != 0 {
			if len(iface.HardwareAddr) > 0 {
				return iface.HardwareAddr.String()
			}
		}
	}

	return ""
}

// DeriveSigningKey derives a signing key from password and bundle hash
func DeriveSigningKey(password string, bundleHash string, salt string) ([]byte, error) {
	combined := password + bundleHash
	fullSalt := "custody_signature_v1" + salt
	key := pbkdf2.Key([]byte(combined), []byte(fullSalt), 100000, 32, sha256.New)
	return key, nil
}

// ComputeEntryHash computes the hash of a custody entry
func ComputeEntryHash(entry CustodyEntry) (string, error) {
	// Create copy and clear signature
	entryCopy := entry
	entryCopy.Signature = ""

	// Marshal to JSON
	data, err := json.Marshal(entryCopy)
	if err != nil {
		return "", err
	}

	// Compute SHA256
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:]), nil
}

// SignEntry signs a custody entry
func SignEntry(entry CustodyEntry, password string, bundleHash string) (string, error) {
	// Derive signing key
	signingKey, err := DeriveSigningKey(password, bundleHash, "")
	if err != nil {
		return "", err
	}

	// Compute entry hash
	entryHash, err := ComputeEntryHash(entry)
	if err != nil {
		return "", err
	}

	// Create HMAC
	mac := hmac.New(sha256.New, signingKey)
	mac.Write([]byte(entryHash))
	signature := mac.Sum(nil)

	return hex.EncodeToString(signature), nil
}

// VerifyEntrySignature verifies a custody entry signature
func VerifyEntrySignature(entry CustodyEntry, password string, bundleHash string) (bool, error) {
	storedSig := entry.Signature

	// Recompute signature
	computedSig, err := SignEntry(entry, password, bundleHash)
	if err != nil {
		return false, err
	}

	// Decode stored signature
	storedBytes, err := hex.DecodeString(storedSig)
	if err != nil {
		return false, err
	}

	computedBytes, err := hex.DecodeString(computedSig)
	if err != nil {
		return false, err
	}

	// Compare using constant time
	return subtle.ConstantTimeCompare(storedBytes, computedBytes) == 1, nil
}

// LoadCustodyChain loads a custody chain from file
func LoadCustodyChain(chainPath string) (*CustodyChain, error) {
	// Check if file exists
	if _, err := os.Stat(chainPath); os.IsNotExist(err) {
		return nil, nil // Not an error, just doesn't exist
	}

	// Read file
	data, err := os.ReadFile(chainPath)
	if err != nil {
		return nil, err
	}

	// Unmarshal
	var chain CustodyChain
	if err := json.Unmarshal(data, &chain); err != nil {
		return nil, err
	}

	return &chain, nil
}

// SaveCustodyChain saves a custody chain to file
func SaveCustodyChain(chain *CustodyChain, chainPath string) error {
	data, err := json.MarshalIndent(chain, "", "  ")
	if err != nil {
		return err
	}

	return os.WriteFile(chainPath, data, 0644)
}

// VerifyCustodyChain verifies the integrity of a custody chain
func VerifyCustodyChain(chain *CustodyChain, password string) (bool, []string, error) {
	var issues []string

	for i, entry := range chain.Entries {

		// 1. Verify sequence number
		expectedSeq := i + 1
		if entry.Seq != expectedSeq {
			issues = append(issues,
				fmt.Sprintf("Entry #%d: Invalid sequence number (expected %d, got %d)",
					expectedSeq, expectedSeq, entry.Seq))
		}

		// 2. Verify signature
		validSig, err := VerifyEntrySignature(entry, password, chain.BundleHash)
		if err != nil {
			return false, issues, err
		}
		if !validSig {
			issues = append(issues,
				fmt.Sprintf("Entry #%d: Invalid signature", entry.Seq))
		}

		// 3. Verify hash chain (CRITICAL FIX)
		if i > 0 {
			prevStoredHash := chain.Entries[i-1].EntryHash
			if prevStoredHash != entry.PrevEntryHash {
				issues = append(issues,
					fmt.Sprintf("Entry #%d: Hash chain broken", entry.Seq))
			}
		}

		// 4. Verify entry hash integrity (optional but recommended)
		recomputedHash, err := ComputeEntryHash(entry)
		if err != nil {
			return false, issues, err
		}
		if recomputedHash != entry.EntryHash {
			issues = append(issues,
				fmt.Sprintf("Entry #%d: Entry hash mismatch (entry modified)", entry.Seq))
		}
	}

	return len(issues) == 0, issues, nil
}


// CreateCustodyChain creates a new custody chain
func CreateCustodyChain(caseID, caseName, bundleHash, originalInvestigator, bundleCreated string, analyst AnalystInfo, system SystemInfo, verification VerificationInfo, password string) (*CustodyChain, error) {
	chain := &CustodyChain{
		CaseID:               caseID,
		CaseName:             caseName,
		BundleHash:           bundleHash,
		OriginalInvestigator: originalInvestigator,
		BundleCreated:        bundleCreated,
		CustodyStarted:       time.Now().UTC().Format("2006-01-02 15:04:05 MST"),
		Entries:              []CustodyEntry{},
	}

	// Create first entry
	entry := CustodyEntry{
		Seq:           1,
		Action:        "ACCESSED",
		Timestamp:     time.Now().UTC().Format("2006-01-02 15:04:05 MST"),
		Analyst:       analyst,
		System:        system,
		Verification:  verification,
		PrevEntryHash: "", // First entry
	}

	// Compute entry hash
	entryHash, err := ComputeEntryHash(entry)
	if err != nil {
		return nil, err
	}
	entry.EntryHash = entryHash

	// Sign entry
	signature, err := SignEntry(entry, password, bundleHash)
	if err != nil {
		return nil, err
	}
	entry.Signature = signature

	chain.Entries = append(chain.Entries, entry)

	return chain, nil
}

// AddCustodyEntry adds a new entry to an existing custody chain
func AddCustodyEntry(chain *CustodyChain, analyst AnalystInfo, system SystemInfo, verification VerificationInfo, password string) error {
	lastEntry := chain.Entries[len(chain.Entries)-1]

	entry := CustodyEntry{
		Seq:           len(chain.Entries) + 1,
		Action:        "ACCESSED",
		Timestamp:     time.Now().UTC().Format("2006-01-02 15:04:05 MST"),
		Analyst:       analyst,
		System:        system,
		Verification:  verification,
		PrevEntryHash: lastEntry.EntryHash,
	}

	// Compute entry hash
	entryHash, err := ComputeEntryHash(entry)
	if err != nil {
		return err
	}
	entry.EntryHash = entryHash

	// Sign entry
	signature, err := SignEntry(entry, password, chain.BundleHash)
	if err != nil {
		return err
	}
	entry.Signature = signature

	chain.Entries = append(chain.Entries, entry)

	return nil
}

// VerifyAndGenerateReport verifies custody chain and generates a JSON report
func VerifyAndGenerateReport(chainPath string, password string, outputPath string) error {
	// Load chain
	chain, err := LoadCustodyChain(chainPath)
	if err != nil {
		return fmt.Errorf("failed to load custody chain: %w", err)
	}

	if chain == nil {
		return fmt.Errorf("custody chain file not found: %s", chainPath)
	}

	// Create report
	report := CustodyReport{
		ReportGenerated:      time.Now().UTC().Format("2006-01-02 15:04:05 MST"),
		CaseID:               chain.CaseID,
		CaseName:             chain.CaseName,
		OriginalInvestigator: chain.OriginalInvestigator,
		BundleCreated:        chain.BundleCreated,
		CustodyStarted:       chain.CustodyStarted,
		TotalEntries:         len(chain.Entries),
		Entries:              make([]CustodyReportEntry, 0),
	}

	// Convert entries (without hashes and signatures)
	for _, entry := range chain.Entries {
		reportEntry := CustodyReportEntry{
			EntryNumber:  entry.Seq,
			Action:       entry.Action,
			Timestamp:    entry.Timestamp,
			Analyst:      entry.Analyst,
			System:       entry.System,
			Verification: entry.Verification,
		}
		report.Entries = append(report.Entries, reportEntry)
	}

	// Verify chain if password provided
	if password != "" {
		valid, errors, err := VerifyCustodyChain(chain, password)
		if err != nil {
			return fmt.Errorf("failed to verify custody chain: %w", err)
		}

		report.Verified = valid
		if valid {
			report.ChainStatus = "VERIFIED - All signatures valid, hash chain intact, no tampering detected"
		} else {
			report.ChainStatus = "COMPROMISED - Chain has been tampered with"
			report.Issues = errors
		}
	} else {
		report.Verified = false
		report.ChainStatus = "NOT VERIFIED - Password not provided for signature verification"
	}

	// Write report to file
	reportJSON, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal report: %w", err)
	}

	if err := os.WriteFile(outputPath, reportJSON, 0644); err != nil {
		return fmt.Errorf("failed to write report: %w", err)
	}

	return nil
}