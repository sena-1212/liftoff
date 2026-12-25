package store

// Kind는 배포 종류다. 종류를 더하면 kinds에 그 성질을 적는다.
type Kind string

const (
	KindAuto         Kind = "auto"
	KindRollback     Kind = "rollback"
	KindRedeploy     Kind = "redeploy"
	KindDeployLatest Kind = "deploy_latest"
	// 재개할 때 전에 서비스하던 이미지를 빌드 없이 다시 띄운다.
	KindRestore Kind = "restore"
	// 서비스 중인 커밋을 지금 저장된 환경 변수로 배포한다. 빌드에 쓰는 값이 그대로면 이미지도 그대로 쓴다.
	KindEnvChange Kind = "env_change"
)

// kindTraits는 종류마다 다른 성질이다. 모르는 종류는 모두 false로 본다.
type kindTraits struct {
	// reusesImage는 기록에 적힌 이미지를 빌드 없이 띄운다는 뜻이다. 이미지가 없을 때만 빌드한다.
	reusesImage bool
	// superseded는 대기 중에 새 push나 최신 배포 요청이 오면 건너뛴다는 뜻이다.
	superseded bool
	// usesBranchHead는 시작할 때 브랜치의 최신 커밋을 고른다는 뜻이다. 아니면 접수할 때 고른 커밋을 쓴다.
	usesBranchHead bool
	// usesSourceEnv는 지금 저장된 환경 변수 대신 원본 배포가 고정한 버전을 쓴다는 뜻이다.
	usesSourceEnv bool
	// skipsAccessCheck는 시작하기 전에 주인의 승인과 저장소 접근을 확인하지 않는다는 뜻이다.
	skipsAccessCheck bool
}

var kinds = map[Kind]kindTraits{
	KindAuto:         {superseded: true, usesBranchHead: true},
	KindDeployLatest: {superseded: true, usesBranchHead: true},
	KindRedeploy:     {superseded: true},
	KindRollback:     {reusesImage: true, usesSourceEnv: true},
	KindRestore:      {reusesImage: true, usesSourceEnv: true, skipsAccessCheck: true},
	KindEnvChange:    {superseded: true, reusesImage: true},
}

// 부분 색인을 쓰려면 SQL에 값이 글자로 있어야 한다. 아래 목록이 kinds와 같은지는 시험이 본다.
const (
	// SQLImageKinds는 reusesImage인 종류다.
	SQLImageKinds = `('rollback', 'restore', 'env_change')`
	// sqlSourceEnvKinds는 usesSourceEnv인 종류다.
	sqlSourceEnvKinds = `('rollback', 'restore')`
	// SQLSupersededKinds는 superseded인 종류다.
	SQLSupersededKinds = `('auto', 'deploy_latest', 'redeploy', 'env_change')`
)

// UsesBranchHead는 시작할 때 브랜치의 최신 커밋을 고르는 종류인지다.
func (k Kind) UsesBranchHead() bool { return kinds[k].usesBranchHead }

// NeedsAccessCheck는 시작하기 전에 주인의 승인과 저장소 접근을 확인하는 종류인지다.
func (k Kind) NeedsAccessCheck() bool { return !kinds[k].skipsAccessCheck }
