package recovery

// Certificate receipts never share finance or security object identities.
func NewCertificateR2Journal(c R2Config) (*ObjectJournal, error) {
	j, err := NewR2Journal(c)
	if err != nil {
		return nil, err
	}
	j.prefix = "certificate-receipts/v1/"
	return j, nil
}
