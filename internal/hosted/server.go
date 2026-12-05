package hosted

import "context"

// Options configures a production Server.
type Options struct {
	// Name is the product's name on the pages; empty means RouteMate.
	Name string
	// Pricing is what the pages say the plans cost; the zero value is the
	// current price.
	Pricing Pricing
	// BaseURL is the public origin, such as https://routemate.city.
	BaseURL string
	// MailDomain is the domain contact addresses use; empty means the
	// site's mail domain. It is independent of BaseURL: the pages may
	// be served from a host that cannot receive mail.
	MailDomain string
	// FirebaseProject is the project whose ID tokens are accepted.
	FirebaseProject string
	// EmailSender delivers email sign-in links.
	EmailSender EmailSender
	// ReadyUpstream checks the journey backend for readiness; nil skips
	// it. It must not spend any caller budget: production passes a direct
	// reachability probe.
	ReadyUpstream func(ctx context.Context) error
	// BillingHook cancels the subscription when an account is deleted.
	BillingHook BillingHook
	// Stripe switches billing on.
	Stripe StripeConfig
	// SignIn switches Sign in with Google and Apple on.
	SignIn SignInConfig
}

// New returns the hosted server over store. It carries the configured
// product name and base URL into the mail sender, so the pages and the
// mail name the same product and link the same origin.
func New(store *Store, opts Options) *Server {
	if sender, ok := opts.EmailSender.(*ResendSender); ok && sender != nil {
		if sender.Name == "" {
			sender.Name = opts.Name
		}
		if sender.BaseURL == "" {
			sender.BaseURL = opts.BaseURL
		}
	}
	s := &Server{
		store:           store,
		name:            opts.Name,
		pricing:         opts.Pricing,
		BaseURL:         opts.BaseURL,
		mailDomain:      opts.MailDomain,
		firebaseProject: opts.FirebaseProject,
		emailSender:     opts.EmailSender,
		billingHook:     opts.BillingHook,
		idp:             newIDPSignIn(opts.SignIn),
		readyUpstream:   opts.ReadyUpstream,
	}
	if opts.Stripe.SecretKey != "" {
		s.billing = newBilling(store, opts.Stripe)
		if s.billingHook == nil {
			s.billingHook = s.billing
		}
	}
	return s
}
