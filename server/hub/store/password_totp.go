package store

// PasswordTOTP contains the credentials that stay on the enrolling entry.
// Secret is an authenticated ciphertext tied to DeviceID.
type PasswordTOTP struct {
	DeviceID string
	Salt     []byte
	Hash     []byte
	Secret   []byte
}

func (s *Store) PasswordTOTP(username string) (PasswordTOTP, error) {
	var p PasswordTOTP
	err := s.db.QueryRow(`SELECT device_id, password_salt, password_hash, secret
		FROM password_totp WHERE username = ?`, username).Scan(&p.DeviceID, &p.Salt, &p.Hash, &p.Secret)
	return p, err
}

func (s *Store) PasswordTOTPDevices() ([]string, error) {
	rows, err := s.db.Query(`SELECT device_id FROM password_totp`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *Store) AddPasswordTOTP(username string, p PasswordTOTP, step int64) error {
	_, err := s.db.Exec(`INSERT INTO password_totp
		(device_id, username, password_salt, password_hash, secret, last_step)
		VALUES (?, ?, ?, ?, ?, ?)`, p.DeviceID, username, p.Salt, p.Hash, p.Secret, step)
	return err
}

// UsePasswordTOTPStep atomically consumes a code across concurrent requests.
func (s *Store) UsePasswordTOTPStep(deviceID string, step int64) (bool, error) {
	result, err := s.db.Exec(`UPDATE password_totp SET last_step = ?
		WHERE device_id = ? AND last_step < ?`, step, deviceID, step)
	if err != nil {
		return false, err
	}
	rows, err := result.RowsAffected()
	return rows == 1, err
}

func (s *Store) DeletePasswordTOTP(deviceID string) error {
	_, err := s.db.Exec(`DELETE FROM password_totp WHERE device_id = ?`, deviceID)
	return err
}
