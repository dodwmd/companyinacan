-- Money received for an exercise that will not be issued has one way out: a person records that it
-- was refunded (specs/082-equity-paid-exercise). Only that adds a transition to the lifecycle of
-- 002: payment_recorded -> cancelled, and only together with who refunded it and when.
ALTER TABLE exercises ADD COLUMN refunded_on TEXT;
ALTER TABLE exercises ADD COLUMN refunded_by TEXT;

DROP TRIGGER exercises_lifecycle;
CREATE TRIGGER exercises_lifecycle BEFORE UPDATE ON exercises
WHEN NEW.status != OLD.status AND NOT ((OLD.status, NEW.status) IN (VALUES
     ('requested', 'approved'), ('requested', 'rejected'), ('requested', 'cancelled'),
     ('approved', 'payment_recorded'), ('approved', 'cancelled'),
     ('payment_recorded', 'issued'))
  OR (OLD.status = 'payment_recorded' AND NEW.status = 'cancelled'
      AND IFNULL(NEW.refunded_on, '') != '' AND IFNULL(NEW.refunded_by, '') != ''))
BEGIN SELECT RAISE(ABORT, 'illegal exercise status transition'); END;

-- A refund is recorded once, on a paid exercise, never by its requester, and leaves the record of
-- the payment as it was.
CREATE TRIGGER exercises_refund BEFORE UPDATE ON exercises
WHEN (IFNULL(NEW.refunded_on, '') != IFNULL(OLD.refunded_on, '') OR IFNULL(NEW.refunded_by, '') != IFNULL(OLD.refunded_by, ''))
  AND NOT (OLD.status = 'payment_recorded' AND NEW.status = 'cancelled' AND IFNULL(NEW.refunded_by, '') != OLD.requested_by
    AND NEW.paid_minor IS OLD.paid_minor AND NEW.paid_on IS OLD.paid_on AND NEW.payment_by IS OLD.payment_by)
BEGIN SELECT RAISE(ABORT, 'a refund is recorded once, on a paid exercise, and not by its requester'); END;

-- The record of a payment is written once. sens_payment_ref is not part of this: key rotation
-- re-seals it, and erasure and retention clear it.
CREATE TRIGGER exercises_payment_frozen BEFORE UPDATE ON exercises
WHEN OLD.paid_on IS NOT NULL
  AND (NEW.paid_minor IS NOT OLD.paid_minor OR NEW.paid_on IS NOT OLD.paid_on OR NEW.payment_by IS NOT OLD.payment_by)
BEGIN SELECT RAISE(ABORT, 'a recorded payment cannot be changed'); END;
