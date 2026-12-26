# Java 프로젝트가 요구하는 JDK를 빌드 도구에 물어 갖춘다. /app에서 돈다.
# build <명령>: 처음 부를 때 묻고, 고른 JDK로 명령을 실행한다. 묻지 못하면 기본 JDK로 실행한다.
# finish: 빌드한 결과까지 보고 앱을 띄울 JDK를 정한다. 기본 JDK가 아니면 .liftoff/java에 넣는다.
LIFTOFF_JAVA_DIR=${LIFTOFF_JAVA_DIR:-/liftoff/java}
export LIFTOFF_JAVA_DIR
dir=$LIFTOFF_JAVA_DIR
. "$dir/config"

property() { "$1" -XshowSettings:properties -version 2>&1 | sed -n "s/^ *$2 = //p"; }
major() { property "$1/bin/java" java.specification.version | sed 's/^1\.//'; }

# install은 jdks에 있는 이름(17, corretto-17)의 JDK를 설치하고 home에 그 폴더를 적는다.
install() {
    version=$(sed -n "s/^$1 //p" "$dir/jdks")
    [ -n "$version" ] || return 1
    echo "Installing JDK $version"
    mise install "java@$version" && home=$(mise where "java@$version") && [ -x "$home/bin/java" ] || {
        echo "Could not install JDK $version."
        return 1
    }
    installed=1
}

# vendor는 Gradle의 배포사를 jdks의 이름 앞부분으로 바꾼다. 모르는 배포사면 비운다.
vendor() {
    case $(printf '%s' "$1" | tr 'A-Z' 'a-z') in
    *amazon* | *corretto*) echo corretto- ;;
    *azul* | *zulu*) echo zulu- ;;
    *bellsoft* | *liberica*) echo liberica- ;;
    *microsoft*) echo microsoft- ;;
    *sap*) echo sapmachine- ;;
    *ibm* | *semeru*) echo semeru-openj9- ;;
    *graal*) echo graalvm-community- ;;
    *oracle*) echo oracle- ;;
    *jetbrains*) echo jetbrains- ;;
    *adoptium* | *temurin*) echo temurin- ;;
    esac
}

ask_gradle() {
    rm -f "$dir/answer"
    JAVA_HOME=$runner ASDF_DATA_DIR=/mise timeout 300 sh ./gradlew -q -Pproduction -Dorg.gradle.configuration-cache=false \
        -Dorg.gradle.unsafe.isolated-projects=false -I "$dir/ask.gradle" help >"$dir/log" 2>&1 </dev/null
    [ -s "$dir/answer" ]
}

prepare_gradle() {
    have=$(major "$base")
    if [ "$have" -lt "$GRADLE_OLDEST" ] || { [ "$GRADLE_NEWEST" -gt 0 ] && [ "$have" -gt "$GRADLE_NEWEST" ]; }; then
        ! install "$GRADLE_JDK" || runner=$home
    fi
    first=$runner
    if ! ask_gradle; then
        # 이어 쓰던 옛 JDK에서는 새 플러그인이 돌지 않을 수 있다.
        if [ -z "$PINNED" ] && [ "$(major "$runner")" -lt "$GRADLE_JDK" ] && install "$GRADLE_JDK" && runner=$home && ask_gradle; then
            :
        else
            runner=$first
            echo "Could not ask Gradle which JDK the project needs. Building with JDK $(major "$runner")."
            tail -n 5 "$dir/log"
            return
        fi
    fi
    newest=0 need=0
    while read -r kind number detail; do
        name=$number
        case $kind in
        release)
            [ "$number" -le "$need" ] || need=$number
            continue
            ;;
        missing)
            brand=$(vendor "$detail")
            install "$brand$number" && name=$brand$number || continue
            ;;
        toolchain) home=$detail ;;
        *) continue ;;
        esac
        [ "$number" -le "$newest" ] || newest=$number newest_home=$home newest_name=$name
    done <"$dir/answer"
    if [ "$newest" -gt 0 ] && { [ -z "$PINNED" ] || [ "$newest" -gt "$have" ]; }; then
        want=$newest_home want_name=$newest_name
    fi
    if [ "$GRADLE_NEWEST" -eq 0 ] || [ "$need" -le "$GRADLE_NEWEST" ]; then
        raise
    fi
    [ "$runner" = "$first" ] || JAVA_HOME=$first sh ./gradlew --stop >/dev/null 2>&1 </dev/null
}

prepare_maven() {
    if ! timeout 300 $MAVEN -q -B -Pproduction org.apache.maven.plugins:maven-help-plugin:3.5.1:effective-pom "-Doutput=$dir/answer" >"$dir/log" 2>&1 </dev/null ||
        ! [ -s "$dir/answer" ]; then
        echo "Could not ask Maven which JDK the project needs. Building with JDK $(major "$base")."
        tail -n 5 "$dir/log"
        return
    fi
    need=$(grep -oE '<(release|source|target|jvmTarget|maven\.compiler\.(release|source|target)|kotlin\.compiler\.jvmTarget)> *(1\.)?[0-9]+ *<' "$dir/answer" |
        sed -E 's/.*> *(1\.)?([0-9]+) *<$/\2/' | sort -n | tail -n 1)
    need=${need:-0}
    raise
}

# raise는 빌드 도구를 돌리는 JDK로 컴파일하는 프로젝트가 더 새 JDK를 요구하면(need) 그것으로 돌린다.
raise() {
    [ -z "$FIXED" ] && [ "$need" -gt "$(major "$runner")" ] && install "$need" || return 0
    runner=$home
    [ "$need" -le "$(major "$want")" ] || want=$home want_name=$need
}

prepare() {
    runner=$base want=$base want_name="" installed=""
    if [ -n "$MAVEN" ]; then prepare_maven; else prepare_gradle; fi
    [ -z "$FIXED" ] || want=$base want_name=""
    for name in runner want want_name installed; do
        eval "printf \"%s='%s'\\n\" $name \"\$$name\""
    done >"$dir/state"
}

base=$(property java java.home)
base=${base%/jre}
runner=$base want=$base want_name="" installed=""
case $1 in
build)
    shift
    [ -e "$dir/state" ] || [ -z "$base" ] || (prepare) || :
    [ ! -e "$dir/state" ] || . "$dir/state"
    [ "$runner" = "$base" ] || export JAVA_HOME="$runner" PATH="$runner/bin:$PATH"
    # Gradle은 asdf의 폴더에서 toolchain을 찾고, mise는 같은 구조로 설치한다.
    [ -z "$installed" ] || export ASDF_DATA_DIR=/mise
    exec "$@"
    ;;
finish)
    [ ! -e "$dir/state" ] || . "$dir/state"
    : >.liftoff-jdk
    if [ -s .liftoff-start-jar ]; then
        # 배포할 클래스가 앱을 띄울 JDK보다 새 버전으로 컴파일됐으면 실행되지 않는다.
        jar=$(cat .liftoff-start-jar)
        for class in $(unzip -p "$jar" META-INF/MANIFEST.MF | tr -d '\r' | sed -n 's/^Start-Class: //p; s/^Main-Class: //p' | tr . /); do
            needs=$(unzip -p "$jar" "$class.class" "BOOT-INF/classes/$class.class" 2>/dev/null | head -c 8 | od -An -tu1 | awk 'NF == 8 { print $7 * 256 + $8 - 44 }')
            runs=$(major "$want")
            [ "${needs:-0}" -gt "${runs:-99}" ] || continue
            if [ -n "$FIXED" ] || ! install "$needs"; then
                echo "The app is compiled for release version $needs, but it would run on Java $runs."
                exit 1
            fi
            want=$home want_name=$needs
        done
    fi
    if [ "$want" != "$base" ]; then
        rm -rf .liftoff/java
        mkdir -p .liftoff/java && cp -a "$want/." .liftoff/java/ || exit 1
        # 다음 빌드가 이 버전으로 시작하면 이미지에 JDK가 하나만 든다.
        sed -n "s/^$want_name \([0-9]\)/\1/p" "$dir/jdks" >.liftoff-jdk
    fi
    echo "Runtime JDK: $(property "$want/bin/java" java.runtime.version)"
    ;;
esac
