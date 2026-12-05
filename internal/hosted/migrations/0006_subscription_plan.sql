-- 0006_subscription_plan: what the account page says about a subscription:
-- monthly or yearly, and when a cancelled one that still runs ends.
ALTER TABLE stripe_subscriptions ADD COLUMN plan TEXT NOT NULL DEFAULT '';
ALTER TABLE stripe_subscriptions ADD COLUMN cancel_at TEXT;
