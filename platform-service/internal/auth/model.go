package auth

// The "password" binding tag is validator.ValidatePassword (8+ chars, max 72
// bytes, upper/lower/number/special), registered in internal/util/validator.
// Login deliberately does not use it: the stored hash is the judge there.

type RegisterType struct {
	Email    string `json:"email" binding:"required,email"`
	Password string `json:"password" binding:"required,password"`
	FullName string `json:"full_name" binding:"required,min=3,max=100"`
}

type LoginType struct {
	Email string `json:"email" binding:"required,email"`
	// No complexity rules here: the stored hash is the judge, and a policy
	// change must not lock out existing users. Over-long input is handled in
	// Login (same 401 as a wrong password).
	Password string `json:"password" binding:"required"`
}

// UserResponse is the only user shape returned to clients: it deliberately
// has no password hash field.
type UserResponse struct {
	ID       string `json:"id"`
	Email    string `json:"email"`
	FullName string `json:"full_name"`
	// Profile picture (set from Google sign-in); empty when none.
	AvatarURL string `json:"avatar_url,omitempty"`
	// Mobile number in E.164 (saved at business registration); empty when none.
	Phone string `json:"phone,omitempty"`
	// Whether the number was verified by OTP (not yet offered by the app).
	PhoneVerified bool `json:"phone_verified"`
}

type AuthResponse struct {
	User         UserResponse `json:"user"`
	AccessToken  string       `json:"access_token"`
	RefreshToken string       `json:"refresh_token"`
}

type VerifyEmailType struct {
	Email string `json:"email" binding:"required,email"`
	Code  string `json:"code" binding:"required,min=6,max=6"`
}

type ResendVerificationEmailType struct {
	Email string `json:"email" binding:"required,email"`
}

type ChangePasswordType struct {
	CurrentPassword string `json:"current_password" binding:"required,max=72"`
	NewPassword     string `json:"new_password" binding:"required,password"`
}

type ForgotPasswordType struct {
	Email string `json:"email" binding:"required,email"`
}

type ResetPasswordType struct {
	Email       string `json:"email" binding:"required,email"`
	Code        string `json:"code" binding:"required,min=6,max=6"`
	NewPassword string `json:"new_password" binding:"required,password"`
}

type RefreshType struct {
	RefreshToken string `json:"refresh_token" binding:"required,max=256"`
}

type LogoutType struct {
	RefreshToken string `json:"refresh_token" binding:"required,max=256"`
}

type GoogleLoginType struct {
	// The ID token the Google Sign-In SDK hands the app (a JWT).
	IDToken string `json:"id_token" binding:"required,max=4096"`
	// Only needed to link Google to an existing password account when Google
	// itself reports the email as unverified (see GoogleLogin).
	Password string `json:"password" binding:"omitempty,max=72"`
}

// GoogleAuthResponse is AuthResponse plus whether this sign-in created the account.
type GoogleAuthResponse struct {
	AuthResponse
	IsNewUser bool `json:"is_new_user"`
}
