# build <명령>: 빌드 도구에 물어 고른 JDK로 명령을 실행한다.
# finish: 앱을 띄울 JDK를 정해 시작한 JDK와 다르면 그 JRE(jres에 없으면 JDK)를 .liftoff/java에 넣고 버전을 .liftoff-jdk에 적는다.
LIFTOFF_JAVA_DIR=${LIFTOFF_JAVA_DIR:-/liftoff/java}
export LIFTOFF_JAVA_DIR
dir=$LIFTOFF_JAVA_DIR
. "$dir/config"

property() { "$1" -XshowSettings:properties -version 2>&1 | sed -n "s/^ *$2 = //p"; }
major() { property "$1/bin/java" java.specification.version | sed 's/^1\.//'; }

# fetch는 mise의 이름으로 JDK나 JRE를 설치하고 home에 그 폴더를 적는다.
fetch() { mise install "java@$1" && home=$(mise where "java@$1") && [ -x "$home/bin/java" ]; }

# install은 jdks에 있는 이름(17, corretto-17)의 JDK를 설치하고 home에 그 폴더를 적는다.
install() {
    version=$(sed -n "s/^$1 //p" "$dir/jdks")
    [ -n "$version" ] || return 1
    echo "Installing JDK $version"
    fetch "$version" || {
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

# gradle은 주어진 JDK에서 Gradle이 프로젝트를 읽을 수 있는지다.
gradle() {
    jdk=$1
    shift
    JAVA_HOME=$jdk ASDF_DATA_DIR=/mise timeout 300 sh ./gradlew -q -Pproduction -Dorg.gradle.configuration-cache=false \
        -Dorg.gradle.unsafe.isolated-projects=false "$@" help >"$dir/log" 2>&1 </dev/null
}

ask_gradle() {
    rm -f "$dir/answer"
    gradle "$1" -I "$dir/ask.gradle"
    [ -s "$dir/answer" ]
}

stop_gradle() { JAVA_HOME=$1 sh ./gradlew --stop >/dev/null 2>&1 </dev/null; }

prepare_gradle() {
    have=$(major "$base")
    if ! ask_gradle "$base"; then
        stop_gradle "$base"
        if [ "$have" != "$GRADLE_JDK" ] && install "$GRADLE_JDK" && ask_gradle "$home"; then
            runner=$home
        else
            echo "Could not ask Gradle which JDK the project needs. Building with JDK $have."
            tail -n 5 "$dir/log"
            return
        fi
    fi
    newest=0 need=0
    while read -r kind number detail; do
        case $kind in
        release)
            [ "$number" -le "$need" ] || need=$number
            continue
            ;;
        missing)
            install "$(vendor "$detail")$number" || continue
            ;;
        toolchain) home=$detail ;;
        *) continue ;;
        esac
        [ "$number" -le "$newest" ] || newest=$number newest_home=$home
    done <"$dir/answer"
    if [ "$newest" -gt 0 ] && { [ -z "$PINNED" ] || [ "$newest" -gt "$have" ]; }; then
        want=$newest_home
    fi
    raise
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

# raise는 프로젝트가 빌드 도구를 돌리는 JDK보다 새 JDK를 요구하면(need) 그것으로 돌린다.
raise() {
    [ -z "$FIXED" ] && [ "$need" -gt "$(major "$runner")" ] && install "$need" || return 0
    if [ -z "$MAVEN" ]; then
        stop_gradle "$runner"
        if ! gradle "$home"; then
            stop_gradle "$home"
            echo "The project needs JDK $need, but its Gradle does not run on it. Building with JDK $(major "$runner")."
            return
        fi
    fi
    runner=$home
    [ "$need" -le "$(major "$want")" ] || want=$home
}

prepare() {
    if [ -n "$MAVEN" ]; then prepare_maven; else prepare_gradle; fi
    [ -z "$FIXED" ] || want=$base
    for name in runner want installed; do
        eval "printf \"%s='%s'\\n\" $name \"\$$name\""
    done >"$dir/state"
}

base=$(property java java.home)
base=${base%/jre}
runner=$base want=$base installed=""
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
            want=$home
        done
    fi
    if [ "$want" != "$base" ]; then
        copy=$want
        case $want in
        */installs/java/*)
            version=$(basename "$(readlink -f "$want")")
            while read -r jdk jre; do
                [ "$jdk" != "$version" ] || ! fetch "$jre" || copy=$home
            done <"$dir/jres"
            ;;
        *) version=$(property "$want/bin/java" java.runtime.version) ;; # Gradle이 받은 JDK
        esac
        echo "$version" >.liftoff-jdk
        rm -rf .liftoff/java
        mkdir -p .liftoff/java && cp -a "$copy/." .liftoff/java/ || exit 1
    fi
    echo "Runtime JDK: $(property "$want/bin/java" java.runtime.version)"
    ;;
esac
