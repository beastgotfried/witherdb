ALTER TABLE pi_verdicts
    DROP CONSTRAINT pi_verdicts_failure_class_check,
    ADD CONSTRAINT pi_verdicts_failure_class_check
        CHECK (failure_class IN ('assertion','compile','resolved'));
