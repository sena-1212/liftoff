-- +goose Up
-- 비공개 저장소도 배포하므로 비공개라서 접근이 끊긴 앱은 없다. 다음 배포 전에 접근을 다시 확인한다.
UPDATE apps SET access_lost_reason = NULL WHERE access_lost_reason = 'private_repository';

-- +goose Down
-- 되돌릴 것이 없다. 이전 서버는 다음 배포 전에 비공개인지 다시 확인한다.
SELECT 1;
