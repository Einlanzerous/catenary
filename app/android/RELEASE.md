# Android release and Play internal testing

`.github/workflows/mobile-release.yml` builds a signed AAB of `dev.dodson.catenary` on every `v*` tag and uploads it to Play's **internal testing** track. `versionName` is the tag without the `v`; `versionCode` is the build's Unix time.

A release build reads `android/key.properties` (gitignored) and fails without it. Debug builds need nothing.

The steps below are the operator's, once. Run them from the repository root.

## 1 · Create the upload key

```sh
. ~/dev-tools/env.sh
umask 077
mkdir -p ~/.config/catenary/release && cd ~/.config/catenary/release
openssl rand -hex 24 | tr -d '\n' > store-password
keytool -genkeypair -v -keystore upload-keystore.jks -storetype PKCS12 \
  -alias upload -keyalg RSA -keysize 4096 -validity 10000 \
  -dname "CN=Catenary" -storepass:file store-password
base64 -w0 upload-keystore.jks > upload-keystore.b64
```

PKCS12 has one password for the store and the key. This is the upload key, not the app signing key: Play App Signing holds that one, and a lost upload key can be reset in the Play Console.

## 2 · Store it in Signet and send it to GitHub

```sh
cd ~/.config/catenary/release
signet set --project catenary --name ANDROID_KEYSTORE_BASE64   < upload-keystore.b64
signet set --project catenary --name ANDROID_KEYSTORE_PASSWORD < store-password
printf '%s' upload | signet set --project catenary --name ANDROID_KEY_ALIAS
signet set --project catenary --name ANDROID_KEY_PASSWORD      < store-password
for n in ANDROID_KEYSTORE_BASE64 ANDROID_KEYSTORE_PASSWORD ANDROID_KEY_ALIAS ANDROID_KEY_PASSWORD; do
  signet target add --secret "catenary/$n" --gh-repo Einlanzerous/catenary
  signet sync --secret "catenary/$n"
done
rm upload-keystore.b64 store-password
```

Keep `upload-keystore.jks` somewhere backed up.

The build also needs the Firebase client config, or the released app has push off. It is the `catenary-service` project's combined `google-services.json`, the one naming both `dev.dodson.catenary` and `dev.dodson.catenary.dev` (Firebase console → Project settings → Your apps). It ships inside every APK, so it is not a secret in the strict sense; it goes the same way to stay out of the repository.

```sh
base64 -w0 google-services.json | signet set --project catenary --name GOOGLE_SERVICES_JSON_BASE64
signet target add --secret catenary/GOOGLE_SERVICES_JSON_BASE64 --gh-repo Einlanzerous/catenary
signet sync --secret catenary/GOOGLE_SERVICES_JSON_BASE64
```

## 3 · Create the app in the Play Console

In <https://play.google.com/console>: **Create app** — name *Catenary*, app, free. Then under **Testing → Internal testing → Testers**, create or pick an email list with the testers in it.

## 4 · First upload, by hand

Google requires the first bundle to be uploaded in the console; it claims the package name. Once the secrets are in place, build it on an existing tag that contains this workflow, and download it:

```sh
gh workflow run mobile-release.yml -R Einlanzerous/catenary -f tag=vX.Y.Z
gh run watch -R Einlanzerous/catenary
gh run download -R Einlanzerous/catenary -n catenary-vX.Y.Z-aab -D ~/Downloads/catenary-aab
```

**Testing → Internal testing → Create new release**: accept Play App Signing, upload `app-release.aab`, then **Save → Review → Start rollout**. Send testers the opt-in link from the *Testers* tab.

## 5 · Automatic uploads

Give a Play service account permission to release this app to testing tracks (**Users and permissions → Invite new users**, the service account's address, app *Catenary*, *Release apps to testing tracks*). Use the account Argosy and Lyceum use, `construct-server@zero-gravity-industries.iam.gserviceaccount.com`. Its key is in `~/construct-server/creds/` and is shared, so leave the file where it is.

```sh
signet set --project catenary --name PLAY_SERVICE_ACCOUNT_JSON < ~/construct-server/creds/zero-gravity-industries-<id>.json
signet target add --secret catenary/PLAY_SERVICE_ACCOUNT_JSON --gh-repo Einlanzerous/catenary
signet sync --secret catenary/PLAY_SERVICE_ACCOUNT_JSON
```

From then on every release tag reaches the track with no further steps. While the app is still a draft in the console, the API refuses a completed release, so do step 4 first. If an upload still fails with *Only releases with status draft may be created on draft app*, finish the setup tasks on the app's dashboard; the privacy policy they ask for is [`PRIVACY.md`](../../PRIVACY.md).
